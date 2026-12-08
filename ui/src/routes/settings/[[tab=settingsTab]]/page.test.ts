import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within, cleanup } from '@testing-library/svelte';
import { tick } from 'svelte';
import Page from './+page.svelte';
import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { SETTINGS_TABS, settingsHref } from '$lib/settingsTabs';
import {
	ApiError,
	blockUser,
	deleteOrganization,
	getMe,
	listAdminOrganizations,
	listAdminUsers,
	listActivityCounts,
	listDirectoryOrganizations,
	setOrganizationProjectLimit,
	unblockUser,
	listHarnessCatalog,
	listInstallProviders,
	getInstallDefault,
	listHarnessImageAudit,
	getResourceCeiling,
	createHarnessImage,
	patchHarnessImage,
	deleteHarnessImage,
	listInstallTokens,
	rotateInstallToken,
	listInstallPermissionRules,
	createInstallPermissionRule,
	getInstallPermissionMode,
	setInstallPermissionMode,
	type HarnessImage,
	type AdminOrganization,
	type AdminUser,
	type Me
} from '$lib/api';
import { mcpRegistry, type McpRegistry } from '$lib/api/mcpRegistry';
import type { McpServer } from '$lib/api/mcpServers';
import { skillsRegistry, type SkillsRegistry } from '$lib/api/skills';
import { profilesRegistry, type ProfilesRegistry } from '$lib/api/profiles';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		getMe: vi.fn(),
		listAdminOrganizations: vi.fn(),
		listAdminUsers: vi.fn(),
		listActivityCounts: vi.fn(),
		listAdminProjects: vi.fn().mockResolvedValue([]),
		listDirectoryOrganizations: vi.fn(),
		setOrganizationProjectLimit: vi.fn(),
		deleteOrganization: vi.fn(),
		blockUser: vi.fn(),
		unblockUser: vi.fn(),
		listHarnessCatalog: vi.fn(),
		listInstallProviders: vi.fn(),
		getInstallDefault: vi.fn(),
		listHarnessImageAudit: vi.fn(),
		getResourceCeiling: vi.fn(),
		setResourceCeiling: vi.fn(),
		createHarnessImage: vi.fn(),
		patchHarnessImage: vi.fn(),
		deleteHarnessImage: vi.fn(),
		listInstallTokens: vi.fn(),
		rotateInstallToken: vi.fn(),
		listInstallPermissionRules: vi.fn(),
		createInstallPermissionRule: vi.fn(),
		getInstallPermissionMode: vi.fn(),
		setInstallPermissionMode: vi.fn()
	};
});

const gotoMock = vi.hoisted(() => vi.fn());
vi.mock('$app/navigation', () => ({ goto: gotoMock }));
// The route is the path (/settings/<segment>) and the query is the URL's: a reactive fake page, with the segment as `params.tab`.
vi.mock('$app/state', async () => {
	const { fakeRoute } = await import('$lib/testing/fakePage.svelte');
	return {
		page: {
			get url() {
				return fakeRoute.page.url;
			},
			get params() {
				return { tab: /^\/settings\/([^/]+)/.exec(fakeRoute.page.url.pathname)?.[1] };
			}
		}
	};
});
vi.mock('$lib/api/mcpRegistry', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, mcpRegistry: vi.fn() };
});
vi.mock('$lib/api/skills', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, skillsRegistry: vi.fn() };
});
vi.mock('$lib/api/profiles', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, profilesRegistry: vi.fn() };
});
vi.mock('$lib/api/huddleMail', () => ({ getHuddleMail: vi.fn(), setHuddleMail: vi.fn() }));

const getMeMock = vi.mocked(getMe);
const listOrgsMock = vi.mocked(listAdminOrganizations);
const listUsersMock = vi.mocked(listAdminUsers);
const deleteOrgMock = vi.mocked(deleteOrganization);
const blockMock = vi.mocked(blockUser);
const setLimitMock = vi.mocked(setOrganizationProjectLimit);
const unblockMock = vi.mocked(unblockUser);

const me = (roles: Me['roles']): Me => ({ id: 'admin-sub', name: 'Root', email: '', avatar: '', roles, multiple_organizations: true });
const admin = me([{ role: 'Admin', domain: 'global' }]);

const empty: AdminOrganization = {
	id: '00000000-0000-4000-8000-000000000001',
	slug: 'quiet',
	name: 'Quiet',
	created_by: 'u-1',
	created_at: '2026-01-02T00:00:00Z',
	project_count: 0,
	provider_count: 1,
	member_count: 2,
	project_limit: 50,
	project_limit_custom: false
};
const busy: AdminOrganization = { ...empty, id: '00000000-0000-4000-8000-000000000002', slug: 'acme-labs', name: 'Acme Labs', project_count: 3, provider_count: 2, member_count: 5, project_limit: 5, project_limit_custom: true };

const user = (subject: string, over: Partial<AdminUser> = {}): AdminUser => ({
	subject,
	name: `Name ${subject}`,
	email: `${subject}@example.com`,
	first_seen: '2026-01-01T00:00:00Z',
	last_seen: '2026-03-04T10:00:00Z',
	admin: false,
	organizations: ['acme-labs'],
	blocked: false,
	...over
});

const problem409 = (detail: string) => new ApiError(409, 'POST x', { type: 'about:blank', status: 409, title: 'Conflict', detail });

const rowOf = (name: string) => screen.getByText(name).closest('li') as HTMLElement;

/** Opens a section the way the menu's link does: the path changes. Old tab names are accepted. */
async function openTab(name: string) {
	const key = SETTINGS_TABS.find((t) => t.label.toLowerCase() === name.toLowerCase())!.key;
	await fakeRoute.goto(`https://huddle.test${settingsHref(key)}`);
	await tick();
}

beforeEach(() => {
	fakeRoute.reset('https://huddle.test/settings');
	vi.clearAllMocks();
	getMeMock.mockResolvedValue(admin);
	listOrgsMock.mockResolvedValue([empty, busy]);
	listUsersMock.mockResolvedValue({ users: [user('u-1'), user('admin-sub', { admin: true, name: 'Root' })] });
	deleteOrgMock.mockResolvedValue(undefined);
});

async function openUsers() {
	await openTab('Users');
	await screen.findByRole('list', { name: 'Users' });
}

describe('the gate', () => {
	it('shows the not-allowed state to anyone but the global Admin, and requests nothing', async () => {
		for (const m of [
			me([{ role: 'Organization Owner', domain: 'org:o1' }]),
			me([{ role: 'Admin', domain: 'org:o1' }]),
			me([]),
			null
		]) {
			getMeMock.mockResolvedValue(m);
			const { unmount } = render(Page);
			expect((await screen.findByRole('alert')).textContent).toContain('You do not have access to this page.');
			expect(screen.queryByRole('tablist')).toBeNull();
			unmount();
		}
		expect(listOrgsMock).not.toHaveBeenCalled();
		expect(listUsersMock).not.toHaveBeenCalled();
		expect(vi.mocked(listInstallProviders)).not.toHaveBeenCalled();
		expect(vi.mocked(getInstallDefault)).not.toHaveBeenCalled();
	});

	it('says so when /me cannot be read, and requests nothing', async () => {
		getMeMock.mockRejectedValue(new Error('503'));
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('Could not check your access');
		expect(listOrgsMock).not.toHaveBeenCalled();
	});
});

describe('the old personal /settings address (IMM-2941)', () => {
	it('sends anyone but the global Admin on to Account > Appearance, replacing the entry', async () => {
		for (const m of [me([{ role: 'Organization Owner', domain: 'org:o1' }]), me([])]) {
			gotoMock.mockClear();
			getMeMock.mockResolvedValue(m);
			const { unmount } = render(Page);
			await screen.findByRole('alert');
			expect(gotoMock).toHaveBeenCalledTimes(1);
			expect(gotoMock).toHaveBeenCalledWith('/account/appearance', { replaceState: true });
			unmount();
		}
	});

	it('keeps the Admin on the page, and does not redirect when /me cannot be read', async () => {
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(gotoMock).not.toHaveBeenCalled();
		cleanup();
		getMeMock.mockRejectedValue(new Error('503'));
		render(Page);
		await screen.findByRole('alert');
		expect(gotoMock).not.toHaveBeenCalled();
	});
});

describe('the Protected namespaces tab (IMM-2916)', () => {
	it('is offered to the global Admin and opens the project picker', async () => {
		render(Page);
		await openTab('Protected namespaces');
		expect(screen.getAllByRole('region')[0].id).toBe('panel-floor');
		expect(screen.getByLabelText('Project')).toBeTruthy();
	});

	it('is not offered to anyone else', async () => {
		getMeMock.mockResolvedValue(me([{ role: 'Admin', domain: 'org:o1' }]));
		render(Page);
		await screen.findByRole('alert');
		expect(screen.queryByRole('region', { name: 'Protected namespaces' })).toBeNull();
	});
});

describe('the Directory tab (IMM-2931)', () => {
	it('is offered to the global Admin and opens the directory on Organizations', async () => {
		vi.mocked(listDirectoryOrganizations).mockResolvedValue({
			rows: [{ id: 'o1', slug: 'acme', name: 'Acme', createdAt: '2026-01-01T00:00:00Z', projectCount: 1, memberCount: 2 }],
			nextCursor: null
		});
		render(Page);
		await openTab('Directory');
		expect(screen.getAllByRole('region')[0].id).toBe('panel-directory');
		expect(await screen.findByRole('table', { name: 'Organizations' })).toBeTruthy();
		expect(listDirectoryOrganizations).toHaveBeenCalledTimes(1);
	});

	it('is not offered to anyone else', async () => {
		getMeMock.mockResolvedValue(me([{ role: 'Admin', domain: 'org:o1' }]));
		render(Page);
		await screen.findByRole('alert');
		expect(screen.queryByRole('region', { name: 'Directory' })).toBeNull();
		expect(listDirectoryOrganizations).not.toHaveBeenCalled();
	});
});

describe('the project limit (IMM-2849)', () => {
	const limitInput = (name: string) => within(rowOf(name)).getByRole('textbox', { name: /Project limit/ }) as HTMLInputElement;

	it('shows each organization\'s limit, saying whether it is the default or the Admin\'s', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		expect(limitInput('Quiet').value).toBe('50');
		expect(within(rowOf('Quiet')).getByText('Project limit (0 used, default)')).toBeTruthy();
		expect(limitInput('Acme Labs').value).toBe('5');
		expect(within(rowOf('Acme Labs')).getByText('Project limit (3 used)')).toBeTruthy();
		// Use default is offered only where there is an override to clear.
		expect(within(rowOf('Quiet')).queryByRole('button', { name: /Use the default project limit/ })).toBeNull();
		expect(within(rowOf('Acme Labs')).getByRole('button', { name: 'Use the default project limit for Acme Labs' })).toBeTruthy();
	});

	it('saves a typed limit and shows the answer', async () => {
		setLimitMock.mockResolvedValue({ project_count: 0, project_limit: 120, custom: true });
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.input(limitInput('Quiet'), { target: { value: ' 120 ' } });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Save project limit of Quiet' }));
		await waitFor(() => expect(setLimitMock).toHaveBeenCalledWith(undefined, empty.id, 120));
		await waitFor(() => expect(limitInput('Quiet').value).toBe('120'));
		expect(screen.getByRole('status').textContent).toBe('Project limit of Quiet is 120.');
		expect(within(rowOf('Quiet')).getByRole('button', { name: 'Use the default project limit for Quiet' })).toBeTruthy();
	});

	it('goes back to the default with a null limit', async () => {
		setLimitMock.mockResolvedValue({ project_count: 3, project_limit: 50, custom: false });
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Acme Labs')).getByRole('button', { name: 'Use the default project limit for Acme Labs' }));
		await waitFor(() => expect(setLimitMock).toHaveBeenCalledWith(undefined, busy.id, null));
		await waitFor(() => expect(limitInput('Acme Labs').value).toBe('50'));
		expect(screen.getByRole('status').textContent).toBe('Project limit of Acme Labs is 50 (the default).');
	});

	it('refuses a value that is not a whole number from 0 to 100000, without a request', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		for (const bad of ['', 'abc', '-1', '1.5', '100001', '1234567']) {
			fireEvent.input(limitInput('Quiet'), { target: { value: bad } });
			fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Save project limit of Quiet' }));
			expect((await screen.findByRole('alert')).textContent, bad).toContain('must be a whole number from 0 to 100000');
		}
		expect(setLimitMock).not.toHaveBeenCalled();
		// 0 and 100000 are the ends of the range.
		setLimitMock.mockResolvedValue({ project_count: 0, project_limit: 0, custom: true });
		fireEvent.input(limitInput('Quiet'), { target: { value: '0' } });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Save project limit of Quiet' }));
		await waitFor(() => expect(setLimitMock).toHaveBeenCalledWith(undefined, empty.id, 0));
		setLimitMock.mockClear();
		fireEvent.input(limitInput('Quiet'), { target: { value: '100000' } });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Save project limit of Quiet' }));
		await waitFor(() => expect(setLimitMock).toHaveBeenCalledWith(undefined, empty.id, 100000));
	});

	it('shows the server reason when saving fails and keeps what was typed', async () => {
		setLimitMock.mockRejectedValue(new ApiError(403, 'PUT x', { type: 'about:blank', status: 403, title: 'Forbidden', detail: 'not the Admin' }));
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.input(limitInput('Quiet'), { target: { value: '7' } });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Save project limit of Quiet' }));
		expect((await screen.findByRole('alert')).textContent).toContain('Could not change the project limit of Quiet. You do not have permission. not the Admin');
		expect(limitInput('Quiet').value).toBe('7');
	});
});

describe('organizations', () => {
	it('lists each organization with its counts and an Activity link', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		expect(within(rowOf('Acme Labs')).getByText(/3 projects, 2 providers, 5 members/)).toBeTruthy();
		expect(within(rowOf('Quiet')).getByText(/0 projects, 1 provider, 2 members/)).toBeTruthy();
		expect(within(rowOf('Acme Labs')).getByRole('link', { name: 'Sessions of Acme Labs' }).getAttribute('href')).toBe('/?organization=acme-labs&scope=all');
	});

	it('shows the API reason when the list cannot be read, in an alert that takes focus', async () => {
		listOrgsMock.mockRejectedValue(new ApiError(403, 'GET x', { type: 'about:blank', status: 403, title: 'Forbidden', detail: 'nope' }));
		render(Page);
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('Could not load organizations. You do not have permission. nope');
		await waitFor(() => expect(document.activeElement).toBe(alert));
	});

	it('deletes an empty organization after a plain confirm, without the cascade', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Delete organization Quiet' }));
		const dialog = screen.getByRole('alertdialog');
		expect(within(dialog).queryByLabelText(/Type/)).toBeNull();
		expect(deleteOrgMock).not.toHaveBeenCalled();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Delete organization' }));
		await waitFor(() => expect(deleteOrgMock).toHaveBeenCalledWith(undefined, empty.id, {}));
		await waitFor(() => expect(listOrgsMock).toHaveBeenCalledTimes(2));
		expect((await screen.findByRole('status')).textContent).toBe('Deleted Quiet.');
	});

	it('cancel closes the dialog and deletes nothing', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Delete organization Quiet' }));
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteOrgMock).not.toHaveBeenCalled();
	});

	it('names what a cascade deletes and keeps the button disabled until the slug is typed exactly', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Acme Labs')).getByRole('button', { name: 'Delete organization Acme Labs' }));
		const dialog = screen.getByRole('alertdialog');
		expect(dialog.textContent).toContain('3 projects');
		expect(dialog.textContent).toContain('2 providers');
		const button = within(dialog).getByRole('button', { name: 'Delete organization and 3 projects' }) as HTMLButtonElement;
		const input = within(dialog).getByLabelText(/Type acme-labs to confirm/);
		expect(button.disabled).toBe(true);
		for (const wrong of ['acme', 'Acme-Labs', 'acme-labs ', 'acme-labs2']) {
			fireEvent.input(input, { target: { value: wrong } });
			expect(button.disabled, wrong).toBe(true);
		}
		fireEvent.click(button);
		expect(deleteOrgMock).not.toHaveBeenCalled();
		fireEvent.input(input, { target: { value: 'acme-labs' } });
		expect(button.disabled).toBe(false);
		fireEvent.click(button);
		await waitFor(() => expect(deleteOrgMock).toHaveBeenCalledWith(undefined, busy.id, { cascade: true }));
	});

	it('shows the server reason when a delete fails, and the alert takes focus', async () => {
		deleteOrgMock.mockRejectedValue(new ApiError(500, 'DELETE x', { type: 'about:blank', status: 500, title: 'Boom', detail: 'a project failed to delete' }));
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Delete organization Quiet' }));
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete organization' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('Quiet could not be deleted. a project failed to delete');
		await waitFor(() => expect(document.activeElement).toBe(alert));
	});
});

describe('users', () => {
	it('is not requested until the Users tab is opened, then lists users with their organizations', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		expect(listUsersMock).not.toHaveBeenCalled();
		await openUsers();
		expect(listUsersMock).toHaveBeenCalledWith(undefined, { limit: 50 });
		expect(within(rowOf('Name u-1')).getByText(/Organizations: acme-labs/)).toBeTruthy();
		expect(within(rowOf('Name u-1')).getByText('u-1@example.com')).toBeTruthy();
	});

	it('requests the first page once however often the tabs are switched', async () => {
		render(Page);
		await openUsers();
		await openTab('Organizations');
		await openTab('Users');
		await screen.findByRole('list', { name: 'Users' });
		expect(listUsersMock).toHaveBeenCalledTimes(1);
		expect(listOrgsMock).toHaveBeenCalledTimes(1);
	});

	it('pages with next_after and appends', async () => {
		listUsersMock.mockResolvedValueOnce({ users: [user('u-1')], next_after: 'u-1' });
		listUsersMock.mockResolvedValueOnce({ users: [user('u-2')] });
		render(Page);
		await openUsers();
		fireEvent.click(screen.getByRole('button', { name: 'Load more users' }));
		await screen.findByText('Name u-2');
		expect(listUsersMock).toHaveBeenLastCalledWith(undefined, { limit: 50, after: 'u-1' });
		expect(screen.getByText('Name u-1')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Load more users' })).toBeNull();
	});

	it('hides Block on yourself and shows it on others', async () => {
		render(Page);
		await openUsers();
		expect(within(rowOf('Name u-1')).getByRole('button', { name: 'Block Name u-1' })).toBeTruthy();
		expect(within(rowOf('Root')).queryByRole('button')).toBeNull();
	});

	it('hides Block on a global Admin row, which the server always refuses', async () => {
		listUsersMock.mockResolvedValue({ users: [user('other-admin', { admin: true, name: 'Other Admin' }), user('u-1')] });
		render(Page);
		await openUsers();
		expect(within(rowOf('Other Admin')).queryByRole('button')).toBeNull();
		expect(within(rowOf('Name u-1')).getByRole('button', { name: 'Block Name u-1' })).toBeTruthy();
	});

	it('blocks after a confirm and then offers Unblock', async () => {
		blockMock.mockResolvedValue(user('u-1', { blocked: true }));
		render(Page);
		await openUsers();
		fireEvent.click(screen.getByRole('button', { name: 'Block Name u-1' }));
		expect(blockMock).not.toHaveBeenCalled();
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Block user' }));
		await waitFor(() => expect(blockMock).toHaveBeenCalledWith(undefined, 'u-1'));
		expect(await screen.findByRole('button', { name: 'Unblock Name u-1' })).toBeTruthy();
		expect(within(rowOf('Name u-1')).getByText('Blocked')).toBeTruthy();
	});

	it('unblocks', async () => {
		listUsersMock.mockResolvedValue({ users: [user('u-1', { blocked: true })] });
		unblockMock.mockResolvedValue(user('u-1'));
		render(Page);
		await openUsers();
		fireEvent.click(screen.getByRole('button', { name: 'Unblock Name u-1' }));
		await waitFor(() => expect(unblockMock).toHaveBeenCalledWith(undefined, 'u-1'));
		expect(await screen.findByRole('button', { name: 'Block Name u-1' })).toBeTruthy();
	});

	it('shows the server reason on a 409, naming the organizations, and the alert takes focus', async () => {
		blockMock.mockRejectedValue(problem409('the last Owner of: acme-labs, quiet'));
		render(Page);
		await openUsers();
		fireEvent.click(screen.getByRole('button', { name: 'Block Name u-1' }));
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Block user' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('Name u-1 could not be blocked. the last Owner of: acme-labs, quiet');
		await waitFor(() => expect(document.activeElement).toBe(alert));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		// Still not blocked in the list.
		expect(screen.getByRole('button', { name: 'Block Name u-1' })).toBeTruthy();
	});
});

describe('dialogs', () => {
	it('Escape closes the delete dialog, deletes nothing and returns focus to the button that opened it', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		const opener = within(rowOf('Acme Labs')).getByRole('button', { name: 'Delete organization Acme Labs' });
		opener.focus();
		fireEvent.click(opener);
		const dialog = screen.getByRole('alertdialog');
		await waitFor(() => expect(document.activeElement).toBe(within(dialog).getByRole('button', { name: 'Cancel' })));
		fireEvent.keyDown(dialog, { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		await waitFor(() => expect(document.activeElement).toBe(opener));
		expect(deleteOrgMock).not.toHaveBeenCalled();
	});

	it('Escape closes the block dialog and returns focus to the Block button', async () => {
		render(Page);
		await openUsers();
		const opener = screen.getByRole('button', { name: 'Block Name u-1' });
		opener.focus();
		fireEvent.click(opener);
		const dialog = screen.getByRole('alertdialog');
		await waitFor(() => expect(document.activeElement).toBe(within(dialog).getByRole('button', { name: 'Cancel' })));
		fireEvent.keyDown(dialog, { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		await waitFor(() => expect(document.activeElement).toBe(opener));
		expect(blockMock).not.toHaveBeenCalled();
	});

	it('Tab wraps inside the open dialog, forwards from the last control and back from the first', async () => {
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Quiet')).getByRole('button', { name: 'Delete organization Quiet' }));
		const dialog = screen.getByRole('alertdialog');
		const cancel = within(dialog).getByRole('button', { name: 'Cancel' });
		const confirm = within(dialog).getByRole('button', { name: 'Delete organization' });
		confirm.focus();
		fireEvent.keyDown(dialog, { key: 'Tab' });
		expect(document.activeElement).toBe(cancel);
		fireEvent.keyDown(dialog, { key: 'Tab', shiftKey: true });
		expect(document.activeElement).toBe(confirm);
	});

	it('reloads the organizations after a failed cascade so the counts are not stale', async () => {
		deleteOrgMock.mockRejectedValue(new ApiError(500, 'DELETE x', { type: 'about:blank', status: 500, title: 'Boom', detail: 'a project failed' }));
		render(Page);
		await screen.findByRole('list', { name: 'Organizations' });
		fireEvent.click(within(rowOf('Acme Labs')).getByRole('button', { name: 'Delete organization Acme Labs' }));
		fireEvent.input(screen.getByLabelText(/Type acme-labs/), { target: { value: 'acme-labs' } });
		listOrgsMock.mockResolvedValue([empty, { ...busy, project_count: 1 }]);
		fireEvent.click(screen.getByRole('button', { name: 'Delete organization and 3 projects' }));
		await screen.findByRole('alert');
		await waitFor(() => expect(listOrgsMock).toHaveBeenCalledTimes(2));
		expect(await within(screen.getByRole('alertdialog')).findByRole('button', { name: 'Delete organization and 1 project' })).toBeTruthy();
		expect(within(rowOf('Acme Labs')).getByText(/1 project,/)).toBeTruthy();
	});
});

describe('Admin page: the image catalog (IMM-2484)', () => {
	const STOCK = '00000000-0000-4000-8000-000000000001';
	const image = (id: string, name: string, o: Partial<HarnessImage> = {}): HarnessImage => ({
		id,
		registry: '',
		name,
		tag: '',
		description: '',
		reference: `192.168.77.10:30500/huddle-go-harness-${name}@sha256:${'a'.repeat(64)}`,
		latest_reference: '',
		update_available: false,
		builtin: false,
		memory_limit: '',
		memory_request: '',
		cpu_limit: '',
		created_by: 'admin-sub',
		updated_by: 'admin-sub',
		created_at: '2026-11-19T00:00:00Z',
		updated_at: '2026-11-19T00:00:00Z',
		...o
	});
	const stock = image(STOCK, 'Stock harness', { builtin: true, reference: '192.168.77.10:30500/huddle-go-harness-claude:abc' });
	const coding = image('img-coding', 'coding', { description: 'Go and Node' });
	const catalogMock = vi.mocked(listHarnessCatalog);
	const withTypes = (images: HarnessImage[]) => ({ images, default_registry: '192.168.77.10:30500', name_prefix: 'huddle-go-harness-' });
	const listMock = {
		mockResolvedValue: (i: HarnessImage[]) => catalogMock.mockResolvedValue(withTypes(i)),
		mockResolvedValueOnce: (i: HarnessImage[]) => catalogMock.mockResolvedValueOnce(withTypes(i)),
		mockRejectedValue: (e: unknown) => catalogMock.mockRejectedValue(e)
	};
	const auditMock = vi.mocked(listHarnessImageAudit);
	const createMock = vi.mocked(createHarnessImage);
	const patchMock = vi.mocked(patchHarnessImage);
	const deleteMock = vi.mocked(deleteHarnessImage);

	beforeEach(() => {
		vi.mocked(getResourceCeiling).mockResolvedValue({ memory_limit: '', memory_request: '', cpu_limit: '' });
		listMock.mockResolvedValue([stock, coding]);
		auditMock.mockResolvedValue([
			{ id: 'a1', kind: 'image', action: 'create', subject: `coding (img-coding)`, detail: coding.reference, actor: 'admin-sub', at: '2026-11-19T10:00:00Z' }
		]);
		createMock.mockResolvedValue(image('img-new', 'media'));
		patchMock.mockResolvedValue(coding);
		deleteMock.mockResolvedValue(undefined);
	});

	async function openImages() {
		await openTab('Images');
		return screen.findByRole('list', { name: 'Images' });
	}

	it('is not offered to a non-Admin, and reads no catalog', async () => {
		getMeMock.mockResolvedValue(me([{ role: 'Organization Owner', domain: 'org:x' }]));
		render(Page);
		await screen.findByText('You do not have access to this page.');
		expect(screen.queryByRole('region', { name: 'Images' })).toBeNull();
		expect(catalogMock).not.toHaveBeenCalled();
	});

	it('lists the catalog with the stock image labelled and not deletable, and the audit', async () => {
		render(Page);
		const list = await openImages();
		const s = within(list).getByText('Stock harness').closest('li') as HTMLElement;
		expect(within(s).getByText('Stock')).toBeTruthy();
		expect(within(s).queryByRole('button', { name: /^Delete/ })).toBeNull();
		const c = within(list).getByText('coding').closest('li') as HTMLElement;
		expect(within(c).getByText(coding.reference)).toBeTruthy();
		expect(within(c).getByRole('button', { name: 'Delete coding' })).toBeTruthy();
		const audit = screen.getByRole('list', { name: 'Catalog changes' });
		expect(within(audit).getByText('create')).toBeTruthy();
		expect(within(audit).getByText(/2026-11-19 10:00/)).toBeTruthy();
	});

	it('adds an image with name, description and reference', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Add an image' }));
		const form = screen.getByRole('form', { name: 'Add an image' });
		const add = within(form).getByRole('button', { name: 'Add image' }) as HTMLButtonElement;
		expect(add.disabled).toBe(true);
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: ' media ' } });
		// The reference is optional (IMM-3109): a name is enough.
		expect(add.disabled).toBe(false);
		const ref = `192.168.77.10:30500/huddle-go-harness-media@sha256:${'b'.repeat(64)}`;
		await fireEvent.input(within(form).getByLabelText('Reference (optional)'), { target: { value: ref } });
		await fireEvent.input(within(form).getByLabelText('Description (optional)'), { target: { value: 'ffmpeg' } });
		expect(add.disabled).toBe(false);
		await fireEvent.click(add);
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, { registry: '192.168.77.10:30500', name: 'media', tag: 'main', reference: ref, description: 'ffmpeg' }));
		expect((await screen.findByRole('status')).textContent).toContain('Added media');
		expect(catalogMock).toHaveBeenCalledTimes(2);
		expect(auditMock).toHaveBeenCalledTimes(2);
	});

	it('adds an image with its own pod resources, leaving empty ones out (IMM-2619)', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Add an image' }));
		const form = screen.getByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'media' } });
		await fireEvent.input(within(form).getByLabelText('Reference (optional)'), { target: { value: 'x@sha256:1' } });
		await fireEvent.input(within(form).getByLabelText('Memory limit'), { target: { value: ' 4Gi ' } });
		await fireEvent.input(within(form).getByLabelText('CPU limit'), { target: { value: '3' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, { registry: '192.168.77.10:30500', name: 'media', tag: 'main', reference: 'x@sha256:1', memory_limit: '4Gi', cpu_limit: '3' }));
	});

	it('shows the resources on an image row only when it overrides one (IMM-2619)', async () => {
		listMock.mockResolvedValue([stock, { ...coding, memory_limit: '4Gi', cpu_limit: '3' }]);
		render(Page);
		const list = await openImages();
		expect(within(list).getByText('Pod resources: memory 4Gi, cpu 3')).toBeTruthy();
		expect(within(list).getAllByText(/Pod resources:/)).toHaveLength(1);
	});

	it('edits resources, sends an empty string to return to the default, and says when they apply (IMM-2619)', async () => {
		listMock.mockResolvedValue([stock, { ...coding, memory_limit: '4Gi' }]);
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Edit coding' }));
		const form = screen.getByRole('form', { name: 'Edit coding' });
		expect((within(form).getByLabelText('Memory limit') as HTMLInputElement).value).toBe('4Gi');
		await fireEvent.input(within(form).getByLabelText('Memory limit'), { target: { value: '' } });
		await fireEvent.input(within(form).getByLabelText('Memory request'), { target: { value: '1Gi' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, 'img-coding', { memory_limit: '', memory_request: '1Gi' }));
		expect((await screen.findByRole('status')).textContent).toContain('New resources apply from each session’s next launch.');
	});

	it('needs a name as well as a reference to add', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Add an image' }));
		const form = screen.getByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Reference (optional)'), { target: { value: 'x@sha256:1' } });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: '   ' } });
		expect((within(form).getByRole('button', { name: 'Add image' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('leaves an empty description out of the add', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Add an image' }));
		const form = screen.getByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'media' } });
		await fireEvent.input(within(form).getByLabelText('Reference (optional)'), { target: { value: 'x@sha256:1' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, { registry: '192.168.77.10:30500', name: 'media', tag: 'main', reference: 'x@sha256:1' }));
	});

	it('shows the server reason when an add is refused (a tag, not a digest)', async () => {
		createMock.mockRejectedValue(new ApiError(422, 'POST x', { type: 'about:blank', status: 422, title: 'Unprocessable', detail: 'not digest-pinned; a catalog image must be digest-pinned and under the allowed prefix' }));
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Add an image' }));
		const form = screen.getByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'media' } });
		await fireEvent.input(within(form).getByLabelText('Reference (optional)'), { target: { value: 'reg/huddle-go-harness-media:latest' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('The image was not added. not digest-pinned; a catalog image must be digest-pinned and under the allowed prefix');
		expect(document.activeElement).toBe(alert);
		// The form keeps what was typed.
		expect((within(form).getByLabelText('Reference (optional)') as HTMLInputElement).value).toBe('reg/huddle-go-harness-media:latest');
	});

	it('shows the registry check\'s 503 when an add cannot be checked (IMM-2924)', async () => {
		const detail = 'could not check that reg/x@sha256:1 exists, because the registry could not be asked (timeout); nothing was saved, try again';
		createMock.mockRejectedValue(new ApiError(503, 'POST x', { type: 'about:blank', status: 503, title: 'Service Unavailable', detail }));
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Add an image' }));
		const form = screen.getByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'media' } });
		await fireEvent.input(within(form).getByLabelText('Reference (optional)'), { target: { value: 'x@sha256:1' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		expect((await screen.findByRole('alert')).textContent).toBe(`The image was not added. ${detail}`);
	});

	it('shows the registry check\'s 422 when an edit names a digest the registry lacks (IMM-2924)', async () => {
		const detail = 'the registry has no image reg/x@sha256:1; check the digest, or push the image first';
		patchMock.mockRejectedValue(new ApiError(422, 'PATCH x', { type: 'about:blank', status: 422, title: 'Unprocessable', detail }));
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Edit coding' }));
		const form = screen.getByRole('form', { name: 'Edit coding' });
		await fireEvent.input(within(form).getByLabelText('Reference'), { target: { value: 'reg/x@sha256:1' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Save' }));
		expect((await screen.findByRole('alert')).textContent).toBe(`coding was not saved. ${detail}`);
		expect(screen.queryByRole('status')).toBeNull();
	});

	it('edits an image, sending only the fields that changed', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Edit coding' }));
		const form = screen.getByRole('form', { name: 'Edit coding' });
		const save = within(form).getByRole('button', { name: 'Save' }) as HTMLButtonElement;
		expect(save.disabled).toBe(true);
		await fireEvent.input(within(form).getByLabelText('Description'), { target: { value: 'Go, Node and Python' } });
		expect(save.disabled).toBe(false);
		await fireEvent.click(save);
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, 'img-coding', { description: 'Go, Node and Python' }));
		expect((await screen.findByRole('status')).textContent).toBe('Saved coding.');
	});

	it('says a changed reference applies from the next launch', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Edit coding' }));
		const form = screen.getByRole('form', { name: 'Edit coding' });
		const ref = `192.168.77.10:30500/huddle-go-harness-coding@sha256:${'c'.repeat(64)}`;
		await fireEvent.input(within(form).getByLabelText('Reference'), { target: { value: ref } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, 'img-coding', { reference: ref }));
		expect((await screen.findByRole('status')).textContent).toContain('next launch');
	});

	it('does not let the stock image\'s reference be changed, only its name and description', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Edit Stock harness' }));
		const form = screen.getByRole('form', { name: 'Edit Stock harness' });
		expect((within(form).getByLabelText('Reference') as HTMLInputElement).disabled).toBe(true);
		expect(within(form).getByText(/runs the deploy’s harness/)).toBeTruthy();
		// Even a value that reached the disabled field is never sent for the stock image.
		await fireEvent.input(within(form).getByLabelText('Reference'), { target: { value: 'other@sha256:1' } });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'Stock' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, STOCK, { name: 'Stock' }));
	});

	it('deletes an image after confirming', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Delete coding' }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Delete “coding”?' });
		expect(deleteMock).not.toHaveBeenCalled();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Delete image' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, 'img-coding'));
		expect((await screen.findByRole('status')).textContent).toContain('Deleted coding');
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('shows the 409 with how many projects allow the image', async () => {
		deleteMock.mockRejectedValue(problem409('2 projects allow this image; it can be deleted once no project does'));
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Delete coding' }));
		const dialog = await screen.findByRole('alertdialog');
		fireEvent.click(within(dialog).getByRole('button', { name: 'Delete image' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('coding was not deleted. 2 projects allow this image; it can be deleted once no project does');
		expect(document.activeElement).toBe(alert);
	});

	it('cancels a delete with Escape, returning focus to the row\'s Delete button', async () => {
		render(Page);
		await openImages();
		const opener = screen.getByRole('button', { name: 'Delete coding' });
		opener.focus();
		fireEvent.click(opener);
		const dialog = await screen.findByRole('alertdialog');
		await waitFor(() => expect(document.activeElement).toBe(within(dialog).getByRole('button', { name: 'Cancel' })));
		await fireEvent.keyDown(dialog, { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteMock).not.toHaveBeenCalled();
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Delete coding' })));
	});

	it('returns focus to the row\'s Delete button on Cancel', async () => {
		render(Page);
		await openImages();
		const opener = screen.getByRole('button', { name: 'Delete coding' });
		opener.focus();
		fireEvent.click(opener);
		const dialog = await screen.findByRole('alertdialog');
		fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Delete coding' })));
	});

	it('keeps Tab inside the delete dialog, wrapping both ways', async () => {
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Delete coding' }));
		const dialog = await screen.findByRole('alertdialog');
		const cancel = within(dialog).getByRole('button', { name: 'Cancel' });
		const confirm = within(dialog).getByRole('button', { name: 'Delete image' });
		confirm.focus();
		const tab = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true });
		confirm.dispatchEvent(tab);
		expect(tab.defaultPrevented).toBe(true);
		expect(document.activeElement).toBe(cancel);
		const back = new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true, bubbles: true, cancelable: true });
		cancel.dispatchEvent(back);
		expect(back.defaultPrevented).toBe(true);
		expect(document.activeElement).toBe(confirm);
		// From the dialog box itself (where it opens), Shift+Tab goes to its last control, not out.
		dialog.focus();
		const fromBox = new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true, bubbles: true, cancelable: true });
		dialog.dispatchEvent(fromBox);
		expect(document.activeElement).toBe(confirm);
		// A Tab between the two is left to the browser.
		cancel.focus();
		const mid = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true });
		cancel.dispatchEvent(mid);
		expect(mid.defaultPrevented).toBe(false);
	});

	it('moves focus to the confirmation once a deleted row is gone', async () => {
		listMock.mockResolvedValueOnce([stock, coding]);
		listMock.mockResolvedValue([stock]);
		render(Page);
		await openImages();
		fireEvent.click(screen.getByRole('button', { name: 'Delete coding' }));
		const dialog = await screen.findByRole('alertdialog');
		fireEvent.click(within(dialog).getByRole('button', { name: 'Delete image' }));
		const status = await screen.findByRole('status');
		await waitFor(() => expect(document.activeElement).toBe(status));
	});

	it('shows a catalog it cannot read as an error', async () => {
		listMock.mockRejectedValue(new ApiError(503, 'GET x'));
		render(Page);
		await openTab('Images');
		expect((await screen.findByRole('alert')).textContent).toBe('Could not load the image catalog. The server refused that (503).');
	});
});

describe('the installation’s MCP servers tab (IMM-2745)', () => {
	const install: McpServer = {
		id: '11111111-1111-4111-8111-111111111111',
		name: 'docs',
		tier: 'install',
		url: 'https://docs.example.com/mcp',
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
	const registryMock = vi.mocked(mcpRegistry);
	let list: ReturnType<typeof vi.fn>;

	beforeEach(() => {
		Element.prototype.scrollIntoView = vi.fn();
		list = vi.fn(async () => [install]);
		registryMock.mockReturnValue({ path: '/x', list } as unknown as McpRegistry);
		fakeRoute.reset('https://huddle.test/settings');
	});

	it('lists the install registry under its own tab and warns about every user of the installation', async () => {
		render(Page);
		await openTab('MCP servers');
		const wiki = await screen.findByRole('list', { name: 'MCP servers' });
		expect(within(wiki).getByText('docs', { selector: 'code' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith({ tier: 'install' });
		expect(screen.getByRole('region', { name: 'MCP servers' })).toBeTruthy();
		fireEvent.click(screen.getByRole('button', { name: /Connect/ }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Connect docs?' });
		expect(within(dialog).getByRole('note').textContent).toContain('Every user of this installation will act as');
	});

	it('does not ask for the install registry until the tab is opened', async () => {
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(list).not.toHaveBeenCalled();
	});

	it('opens on the MCP tab with the sign-in outcome when the callback returns to /settings/mcp-servers', async () => {
		fakeRoute.reset('https://huddle.test/settings/mcp-servers?mcp_server=docs&mcp_result=connected');
		render(Page);
		expect(await screen.findByText('Connected docs.')).toBeTruthy();
		expect(screen.getByRole('region', { name: 'MCP servers' })).toBeTruthy();
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith('/settings/mcp-servers', { replaceState: true }));
	});

	it('never shows the tab, or asks for the registry, to anyone but the global Admin', async () => {
		getMeMock.mockResolvedValue(me([{ role: 'Organization Owner', domain: 'org:o1' }]));
		render(Page);
		await screen.findByText(/not allowed|do not have|Admin/i);
		expect(screen.queryByRole('region', { name: 'MCP servers' })).toBeNull();
		expect(registryMock).not.toHaveBeenCalled();
	});
});

describe('the installation’s Skills tab (IMM-2880)', () => {
	const skill = {
		id: '22222222-2222-4222-8222-222222222222',
		name: 'pdf',
		description: 'Work with PDF files',
		tier: 'install' as const,
		file_count: 2,
		size_bytes: 1024,
		sha256: 'ab',
		created_by: 'u1',
		updated_by: 'u1',
		created_at: '2026-11-28T00:00:00Z',
		updated_at: '2026-11-28T00:00:00Z'
	};
	const registryMock = vi.mocked(skillsRegistry);
	let list: ReturnType<typeof vi.fn>;

	beforeEach(() => {
		list = vi.fn(async () => [skill]);
		registryMock.mockReturnValue({ path: '/x', list } as unknown as SkillsRegistry);
		fakeRoute.reset('https://huddle.test/settings');
	});

	it('lists the install’s skills under its own tab, with the upload form', async () => {
		render(Page);
		await openTab('Skills');
		const skills = await screen.findByRole('list', { name: 'Skills' });
		expect(within(skills).getByText('pdf', { selector: 'code' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith({ tier: 'install' });
		expect(screen.getAllByRole('region', { name: 'Skills' })[0]).toBeTruthy();
		expect(screen.getByRole('form', { name: 'Add a skill' })).toBeTruthy();
	});

	it('does not ask for the skills until the tab is opened, and is never offered to a non-Admin', async () => {
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(list).not.toHaveBeenCalled();
		cleanup();
		getMeMock.mockResolvedValue(me([{ role: 'Organization Owner', domain: 'org:o1' }]));
		render(Page);
		await screen.findByText(/not allowed|do not have|Admin/i);
		expect(screen.queryByRole('region', { name: 'Skills' })).toBeNull();
		expect(registryMock).not.toHaveBeenCalled();
	});
});

describe('the installation’s Profiles tab (IMM-2894)', () => {
	const coder = {
		id: '11111111-1111-4111-8111-111111111111',
		name: 'coder',
		description: 'Writes code',
		tier: 'install' as const,
		provider_id: null,
		model: null,
		allowed_tools: null,
		system_prompt: '',
		created_by: 'u1',
		updated_by: 'u1',
		created_at: '2026-11-28T00:00:00Z',
		updated_at: '2026-11-28T00:00:00Z'
	};
	const registryMock = vi.mocked(profilesRegistry);
	let list: ReturnType<typeof vi.fn>;

	beforeEach(() => {
		list = vi.fn(async () => [coder]);
		registryMock.mockReturnValue({ path: '/x', list } as unknown as ProfilesRegistry);
		fakeRoute.reset('https://huddle.test/settings');
	});

	it('lists the install’s profiles under its own tab, with the add button', async () => {
		render(Page);
		await openTab('Profiles');
		const profiles = await screen.findByRole('list', { name: 'Profiles' });
		expect(within(profiles).getByText('coder', { selector: 'code' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith({ tier: 'install' });
		expect(screen.getAllByRole('region', { name: 'Profiles' })[0]).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Add a profile' })).toBeTruthy();
	});

	it('does not ask for the profiles until the tab is opened, and is never offered to a non-Admin', async () => {
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(list).not.toHaveBeenCalled();
		cleanup();
		getMeMock.mockResolvedValue(me([{ role: 'Organization Owner', domain: 'org:o1' }]));
		render(Page);
		await screen.findByText(/not allowed|do not have|Admin/i);
		expect(screen.queryByRole('region', { name: 'Profiles' })).toBeNull();
		expect(registryMock).not.toHaveBeenCalled();
	});
});

describe('the installation’s Permissions tab (IMM-2908)', () => {
	const rule = {
		id: '33333333-3333-4333-8333-333333333333',
		tool_name: 'Bash',
		rule_content: 'npm test',
		rule: 'Bash(npm test)',
		tier: 'install' as const,
		switched_off: false,
		created_by: 'u1',
		created_at: '2026-11-28T00:00:00Z'
	};

	beforeEach(() => {
		vi.mocked(listInstallPermissionRules).mockReset();
		vi.mocked(listInstallPermissionRules).mockResolvedValue([rule]);
		vi.mocked(createInstallPermissionRule).mockReset();
		vi.mocked(createInstallPermissionRule).mockResolvedValue(rule);
		vi.mocked(getInstallPermissionMode).mockReset();
		vi.mocked(getInstallPermissionMode).mockResolvedValue({ mode: 'ask', ownMode: null, source: 'default', inheritedMode: 'ask', inheritedSource: 'default' });
		vi.mocked(setInstallPermissionMode).mockReset();
		vi.mocked(setInstallPermissionMode).mockResolvedValue({ mode: 'accept_edits', ownMode: 'accept_edits', source: 'install', inheritedMode: 'ask', inheritedSource: 'default' });
		fakeRoute.reset('https://huddle.test/settings');
	});

	it('lists the install’s rules under its own tab and adds one, showing a refusal', async () => {
		render(Page);
		await openTab('Permissions');
		const list = await screen.findByRole('list', { name: 'Always allow rules' });
		expect(within(list).getByText('Bash(npm test)')).toBeTruthy();
		expect(screen.getByRole('region', { name: 'Permissions' })).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Read' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		await waitFor(() => expect(createInstallPermissionRule).toHaveBeenCalledWith(undefined, 'Read', ''));
		vi.mocked(createInstallPermissionRule).mockRejectedValue(
			new ApiError(422, 'POST x', { type: 'about:blank', title: 'Unprocessable Entity', status: 422, detail: 'a Bash rule may not hold a pipe' })
		);
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Bash' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain('a Bash rule may not hold a pipe');
	});

	it('shows the install’s default permission mode on the Permissions tab and saves a choice', async () => {
		render(Page);
		await openTab('Permissions');
		const select = (await screen.findByRole('combobox', { name: /Default permission mode/ })) as HTMLSelectElement;
		expect(select.value).toBe('inherit');
		expect(screen.getByRole('option', { name: 'Inherit (ask from the built-in default)' })).toBeTruthy();
		await fireEvent.change(select, { target: { value: 'accept_edits' } });
		await waitFor(() => expect(setInstallPermissionMode).toHaveBeenCalledWith(undefined, 'accept_edits'));
	});

	it('does not ask for the rules until the tab is opened, and is never offered to a non-Admin', async () => {
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(listInstallPermissionRules).not.toHaveBeenCalled();
		expect(getInstallPermissionMode).not.toHaveBeenCalled();
		cleanup();
		getMeMock.mockResolvedValue(me([{ role: 'Organization Owner', domain: 'org:o1' }]));
		render(Page);
		await screen.findByText(/not allowed|do not have|Admin/i);
		expect(screen.queryByRole('region', { name: 'Permissions' })).toBeNull();
		expect(listInstallPermissionRules).not.toHaveBeenCalled();
	});
});

describe('install providers tab (IMM-2729)', () => {
	beforeEach(() => {
		vi.mocked(listInstallProviders).mockResolvedValue([]);
		vi.mocked(getInstallDefault).mockResolvedValue({ provider_id: null, model: null });
	});

	it('is not offered to a non-Admin, and nothing is requested', async () => {
		getMeMock.mockResolvedValue(me([{ role: 'Provider Manager', domain: 'org:o1' }]));
		render(Page);
		await waitFor(() => expect(getMeMock).toHaveBeenCalled());
		// Let the gate settle, then assert (a mutant that opens the gate must fail an assertion, not a findBy timeout).
		await new Promise((r) => setTimeout(r, 50));
		expect(screen.queryByRole('region', { name: 'Providers' })).toBeNull();
		expect(screen.queryByRole('tablist')).toBeNull();
		expect(screen.getByRole('alert').textContent).toContain('You do not have access to this page.');
		expect(vi.mocked(listInstallProviders)).not.toHaveBeenCalled();
		expect(vi.mocked(getInstallDefault)).not.toHaveBeenCalled();
	});

	it('loads only when the Admin opens it', async () => {
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(vi.mocked(listInstallProviders)).not.toHaveBeenCalled();
		await openTab('Providers');
		expect(await screen.findByRole('heading', { name: 'Install providers' })).toBeTruthy();
		expect(screen.getAllByRole('region', { name: 'Providers' })[0]).toBeTruthy();
		await waitFor(() => expect(vi.mocked(listInstallProviders)).toHaveBeenCalledTimes(1));
		expect(vi.mocked(getInstallDefault)).toHaveBeenCalledTimes(1);
	});
});

describe('the Tokens tab (IMM-2843)', () => {
	it('is offered to the global Admin, and opens the install token form over the install route', async () => {
		vi.mocked(listInstallTokens).mockResolvedValue([]);
		render(Page);
		await screen.findByRole('region', { name: 'Organizations' });
		expect(listInstallTokens).not.toHaveBeenCalled();
		await openTab('Tokens');
		expect(await screen.findByRole('form', { name: 'Create a token' })).toBeTruthy();
		expect(listInstallTokens).toHaveBeenCalled();
		expect(screen.getByLabelText(/^Expires on/)).toBeTruthy();
		expect(screen.getAllByRole('checkbox')).toHaveLength(6);
	});

	it('offers Rotate on an install token, confirms in the page and shows the new secret once (IMM-2842)', async () => {
		const t = { id: 't1', name: 'ops', role: 'Custom', permissions: ['Users: Read'], status: 'active', created_by: 'u', created_at: '2026-11-01T00:00:00Z', last_used_at: null, expires_at: '2027-01-01T00:00:00Z', revoked_at: null, rotated_at: null } as never;
		vi.mocked(listInstallTokens).mockResolvedValue([t]);
		vi.mocked(rotateInstallToken).mockResolvedValue({ token: { ...(t as object), name: 'ops-2' } as never, secret: 'hgo_' + 'C'.repeat(43), previous: t });
		render(Page);
		await openTab('Tokens');
		fireEvent.click(await screen.findByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotateInstallToken).toHaveBeenCalledWith(undefined, 't1'));
		expect((await screen.findByRole('region', { name: 'New token secret' })).textContent).toContain('You will not see it again');
	});

	it('is not offered to anyone else, who never reach the tab bar', async () => {
		getMeMock.mockResolvedValue(me([{ role: 'Organization Owner', domain: 'org:o1' }]));
		render(Page);
		await screen.findByRole('alert');
		expect(screen.queryByRole('region', { name: 'Tokens' })).toBeNull();
		expect(listInstallTokens).not.toHaveBeenCalled();
	});
});

describe('the Activity section (IMM-2946)', () => {
	const zero = { running: 0, queued: 0, idle: 0, waiting: 0, attention: 0, lost: 0, stopping: 0, failed: 0, interrupted: 0, stopped: 0 };
	const org = (id: string, slug: string, name: string, counts: Partial<typeof zero> = {}) => ({ id, slug, name, counts: { ...zero, ...counts } });
	const answer = (organizations: ReturnType<typeof org>[]) => ({ as_of: '2026-12-02T00:00:00Z', organizations });
	const countsMock = vi.mocked(listActivityCounts);
	const region = () => screen.findByRole('region', { name: 'Activity' });

	it('shows the Admin a line per organization with its counts, over any time', async () => {
		countsMock.mockResolvedValue(answer([org('o1', 'acme', 'Acme', { running: 3, attention: 1 }), org('o2', 'quiet', 'Quiet Co')]));
		render(Page);
		await fakeRoute.goto('https://huddle.test/settings/activity');
		const r = await region();
		await within(r).findByRole('link', { name: 'Acme: 3 running, 1 waiting' });
		expect(within(r).getByRole('link', { name: 'Quiet Co: nothing to count' })).toBeTruthy();
		expect(r.textContent).toContain('Failed, Interrupted and Stopped: any time.');
		expect(countsMock).toHaveBeenCalledTimes(1);
		expect((countsMock.mock.calls[0][1] as { updated_since: string }).updated_since).toBe(new Date(0).toISOString());
	});

	it('links each organization to the Sessions page filtered to it, in the Everyone scope (IMM-2947)', async () => {
		countsMock.mockResolvedValue(answer([org('o1', 'acme labs', 'Acme Labs')]));
		render(Page);
		await fakeRoute.goto('https://huddle.test/settings/activity');
		const link = await within(await region()).findByRole('link', { name: /Acme Labs/ });
		expect(link.getAttribute('href')).toBe('/?organization=acme%20labs&scope=all');
	});

	it('says there is nothing while loading, then that there are no organizations', async () => {
		let resolve!: (v: ReturnType<typeof answer>) => void;
		countsMock.mockReturnValue(new Promise((r) => (resolve = r)));
		render(Page);
		await fakeRoute.goto('https://huddle.test/settings/activity');
		expect((await within(await region()).findByRole('status')).textContent).toContain('Loading activity');
		resolve(answer([]));
		expect((await within(await region()).findByText('There are no organizations yet.')).tagName).toBe('P');
		expect(within(await region()).queryByRole('link')).toBeNull();
		expect(within(await region()).queryByRole('status')).toBeNull();
	});

	it('shows a load failure with Try again, which asks again', async () => {
		countsMock.mockRejectedValueOnce(new ApiError(500, 'GET x', { type: 'about:blank', status: 500, title: 'Boom' }));
		countsMock.mockResolvedValueOnce(answer([org('o1', 'acme', 'Acme', { running: 1 })]));
		render(Page);
		await fakeRoute.goto('https://huddle.test/settings/activity');
		expect((await within(await region()).findByRole('alert')).textContent).toContain('Could not load the activity counts.');
		await fireEvent.click(within(await region()).getByRole('button', { name: 'Try again' }));
		await within(await region()).findByRole('link', { name: 'Acme: 1 running' });
		expect(countsMock).toHaveBeenCalledTimes(2);
	});

	it('says a 403 is no access, without a retry', async () => {
		countsMock.mockRejectedValue(new ApiError(403, 'GET x', { type: 'about:blank', status: 403, title: 'Forbidden' }));
		render(Page);
		await fakeRoute.goto('https://huddle.test/settings/activity');
		expect((await within(await region()).findByRole('alert')).textContent).toContain('You do not have access to the activity counts.');
		expect(within(await region()).queryByRole('button', { name: 'Try again' })).toBeNull();
	});

	it('refuses anyone but the global Admin and asks for no counts', async () => {
		for (const m of [me([{ role: 'Admin', domain: 'org:o1' }]), me([{ role: 'Organization Owner', domain: 'org:o1' }]), me([])]) {
			getMeMock.mockResolvedValue(m);
			gotoMock.mockClear();
			const { unmount } = render(Page);
			await fakeRoute.goto('https://huddle.test/settings/activity');
			expect((await screen.findByRole('alert')).textContent).toContain('You do not have access to this page.');
			expect(screen.queryByRole('region', { name: 'Activity' })).toBeNull();
			expect(gotoMock).toHaveBeenCalledWith('/account/appearance', { replaceState: true });
			unmount();
		}
		expect(countsMock).not.toHaveBeenCalled();
	});
});
