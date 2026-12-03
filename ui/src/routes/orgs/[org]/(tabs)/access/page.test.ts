import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor, within, cleanup } from '@testing-library/svelte';
import Page from './+page.svelte';
import {
	listOrganizationBindings,
	bindOrganizationRole,
	unbindOrganizationRole,
	ApiError,
	type RoleBinding,
	listUsers
} from '$lib/api';
import { userDirectory } from '$lib/userDirectory.svelte';
import {
	acme,
	other,
	research,
	user,
	acmeOwner,
	contributor,
	adminBinding,
	contribBinding,
	renderTab
} from '$lib/testing/orgFixtures';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listOrganizationBindings: vi.fn(),
		bindOrganizationRole: vi.fn(),
		unbindOrganizationRole: vi.fn(),
		listUsers: vi.fn()
	};
});

const listBindingsMock = vi.mocked(listOrganizationBindings);
const bindMock = vi.mocked(bindOrganizationRole);
const unbindMock = vi.mocked(unbindOrganizationRole);

beforeEach(() => {
	vi.clearAllMocks();
	userDirectory.clear();
	vi.mocked(listUsers).mockResolvedValue([]);
	listBindingsMock.mockResolvedValue([adminBinding, contribBinding]);
	bindMock.mockResolvedValue(undefined);
	unbindMock.mockResolvedValue(undefined);
});

describe('roles and access tab', () => {
	it('names each bound person with the id beside it and the email in the tooltip, and leaves a token as is (IMM-2202)', async () => {
		listBindingsMock.mockResolvedValue([adminBinding, contribBinding, { subject: 'token:ci-agent', role: 'Contributor', project_id: research.id }]);
		vi.mocked(listUsers).mockResolvedValue([
			{ subject: 'u-1', name: 'Ada Example', email: 'ada@example.com' },
			{ subject: 'u-2', name: 'Bob Example', email: 'bob@example.com' }
		]);
		renderTab(Page);
		const list = await screen.findByRole('list', { name: 'Role bindings' });
		await waitFor(() => expect(within(list).getByText('Bob Example')).toBeTruthy());
		expect(vi.mocked(listUsers).mock.calls.flatMap((c) => c[1])).toEqual(['u-1', 'u-2']);
		const ada = within(list).getByText('Ada Example (you)');
		expect(ada.getAttribute('title')).toBe('ada@example.com \u00b7 u-1');
		expect(ada.nextElementSibling?.textContent).toBe('u-1');
		expect(within(list).getByText('Bob Example').getAttribute('title')).toBe('bob@example.com \u00b7 u-2');
		expect(within(list).getByText('token:ci-agent')).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Remove Contributor from Bob Example in research' })).toBeTruthy();
	});

	it('shows the bindings to an Organization Admin, marking the caller', async () => {
		renderTab(Page);
		const list = await screen.findByRole('list', { name: 'Role bindings' });
		expect(within(list).getByText('u-1 (you)')).toBeTruthy();
		expect(within(list).getByText('Whole organization')).toBeTruthy();
		expect(within(list).getByText('research')).toBeTruthy();
		expect(listBindingsMock).toHaveBeenCalledWith(undefined, acme.id);
	});

	it('hides the bindings, and never asks for them, without RoleBindings: Read', async () => {
		renderTab(Page, { me: contributor });
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to view role bindings in this organization.');
		expect(screen.queryByRole('heading', { name: 'Role bindings' })).toBeNull();
		expect(screen.queryByRole('form', { name: 'Add a role binding' })).toBeNull();
		expect(listBindingsMock).not.toHaveBeenCalled();
	});

	it('hides the bindings from an Organization Admin of another organization', async () => {
		renderTab(Page, { me: user([{ role: 'Organization Admin', domain: `org:${other.id}` }]) });
		await screen.findByRole('alert');
		expect(screen.queryByRole('heading', { name: 'Role bindings' })).toBeNull();
		expect(listBindingsMock).not.toHaveBeenCalled();
	});

	it('binds a user in a project, offering only project roles there', async () => {
		renderTab(Page);
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		fireEvent.input(within(form).getByLabelText('User id'), { target: { value: ' u-3 ' } });
		fireEvent.change(within(form).getByLabelText('Where'), { target: { value: research.id } });
		const roles = within(within(form).getByLabelText('Role')).getAllByRole('option').map((o) => o.textContent);
		expect(roles).toEqual(['Contributor', 'Secrets Manager', 'Project Manager']);
		fireEvent.change(within(form).getByLabelText('Role'), { target: { value: 'Project Manager' } });
		fireEvent.submit(form);
		await waitFor(() =>
			expect(bindMock).toHaveBeenCalledWith(undefined, acme.id, { subject: 'u-3', role: 'Project Manager', project: research.id })
		);
	});

	it('offers Provider Manager and Organization Owner to an Owner, and neither to an Organization Admin (IMM-2243)', async () => {
		const roleOptions = async () => {
			const form = await screen.findByRole('form', { name: 'Add a role binding' });
			return within(within(form).getByLabelText('Role')).getAllByRole('option').map((o) => o.textContent);
		};
		renderTab(Page);
		expect(await roleOptions()).not.toContain('Provider Manager');
		expect(await roleOptions()).not.toContain('Organization Owner');
		cleanup();

		renderTab(Page, { me: acmeOwner });
		const owner = await roleOptions();
		expect(owner).toContain('Provider Manager');
		expect(owner).toContain('Organization Owner');
	});

	it('binds in the whole organization without a project', async () => {
		renderTab(Page);
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		fireEvent.input(within(form).getByLabelText('User id'), { target: { value: 'u-3' } });
		fireEvent.submit(form);
		await waitFor(() => expect(bindMock).toHaveBeenCalledWith(undefined, acme.id, { subject: 'u-3', role: 'Organization Manager' }));
	});

	it('unbinds, naming the project of a project binding', async () => {
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: 'Remove Contributor from u-2 in research' }));
		await waitFor(() =>
			expect(unbindMock).toHaveBeenCalledWith(undefined, acme.id, { subject: 'u-2', role: 'Contributor', project: research.id })
		);
	});

	it('shows why removing the last Organization Owner was refused', async () => {
		unbindMock.mockRejectedValue(
			new ApiError(409, 'DELETE', { type: 'about:blank', status: 409, title: 'Conflict', detail: 'the organization would have no Organization Owner' })
		);
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: 'Remove Organization Admin from u-1 in Whole organization' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('That binding cannot be removed: the organization would have no Organization Owner');
		// Beside the bindings, not at the top of the page, and focused.
		expect(alert.closest('section')?.getAttribute('aria-labelledby')).toBe('org-bindings');
		await waitFor(() => expect(document.activeElement).toBe(alert));
		expect(unbindMock).toHaveBeenCalledWith(undefined, acme.id, { subject: 'u-1', role: 'Organization Admin' });
	});

	it('shows a refused bind in its form, focused', async () => {
		bindMock.mockRejectedValue(
			new ApiError(403, 'POST', { type: 'about:blank', status: 403, title: 'Forbidden', detail: 'you cannot grant Organization Admin' })
		);
		renderTab(Page);
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		fireEvent.input(within(form).getByLabelText('User id'), { target: { value: 'u-3' } });
		fireEvent.submit(form);
		const alert = await within(form).findByRole('alert');
		expect(alert.textContent).toBe('You do not have permission to do that: you cannot grant Organization Admin');
		await waitFor(() => expect(document.activeElement).toBe(alert));
		// It sits just above the button it is about.
		expect(alert.nextElementSibling?.querySelector('button[type="submit"]')).toBeTruthy();
	});

});

describe('a personal organization (IMM-2739)', () => {
	const personalOrg = { ...acme, personal: true };

	it('warns about providers and the invite-only gate, and offers only projects and project roles', async () => {
		renderTab(Page, { org: personalOrg, me: acmeOwner });
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		const note = screen.getByTestId('personal-members-note');
		expect(note.textContent).toContain('spend the providers added');
		expect(note.textContent).toContain('invite-only');
		const where = within(form).getByLabelText('Where') as HTMLSelectElement;
		expect(Array.from(where.options).map((o) => o.textContent)).toEqual(['research']);
		expect(where.value).toBe(research.id);
		const roles = Array.from((within(form).getByLabelText('Role') as HTMLSelectElement).options).map((o) => o.value);
		expect(roles).not.toContain('Organization Owner');
		expect(roles).not.toContain('Organization Admin');
		expect(roles).toContain('Contributor');
	});

	it('binds in the project, never the whole organization, even with the first form defaults', async () => {
		renderTab(Page, { org: personalOrg, me: acmeOwner });
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		await fireEvent.input(within(form).getByLabelText('User id'), { target: { value: 'u-9' } });
		await fireEvent.submit(form);
		await waitFor(() => expect(bindMock).toHaveBeenCalledTimes(1));
		const body = bindMock.mock.calls[0][2];
		expect(body.project).toBe(research.id);
		expect(body.role).toBe('Contributor');
	});

	it('cannot bind while the organization has no project to bind in', async () => {
		renderTab(Page, { org: personalOrg, me: acmeOwner, projects: [] });
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		expect((within(form).getByRole('button', { name: 'Add binding' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('leaves a team organization as it was: no note, the whole organization offered', async () => {
		renderTab(Page, { me: acmeOwner });
		const form = await screen.findByRole('form', { name: 'Add a role binding' });
		expect(screen.queryByTestId('personal-members-note')).toBeNull();
		const where = within(form).getByLabelText('Where') as HTMLSelectElement;
		expect(Array.from(where.options).map((o) => o.textContent)).toEqual(['Whole organization', 'research']);
	});
});
