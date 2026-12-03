import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor, within, cleanup } from '@testing-library/svelte';
import Page from './+page.svelte';
import {
	listOrganizationInvitations,
	inviteToOrganization,
	revokeInvitation,
	resendInvitation,
	ApiError,
	listUsers
} from '$lib/api';
import { userDirectory } from '$lib/userDirectory.svelte';
import { acme, research, pending, acmeOwner, contributor, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listOrganizationInvitations: vi.fn(),
		inviteToOrganization: vi.fn(),
		revokeInvitation: vi.fn(),
		resendInvitation: vi.fn(),
		listUsers: vi.fn()
	};
});

const listInvitesMock = vi.mocked(listOrganizationInvitations);
const inviteMock = vi.mocked(inviteToOrganization);
const revokeMock = vi.mocked(revokeInvitation);
const resendMock = vi.mocked(resendInvitation);

beforeEach(() => {
	vi.clearAllMocks();
	userDirectory.clear();
	vi.mocked(listUsers).mockResolvedValue([]);
	listInvitesMock.mockResolvedValue([pending]);
	inviteMock.mockResolvedValue({ ...pending, id: 'x', project_id: undefined });
	revokeMock.mockResolvedValue(undefined);
	resendMock.mockResolvedValue(pending);
});

describe('invitations tab (IMM-2250, IMM-2365)', () => {
	const inviteForm = () => screen.findByRole('form', { name: 'Invite by email' });
	const fill = (form: HTMLElement, email: string) => fireEvent.input(within(form).getByLabelText('Email'), { target: { value: email } });
	const apiError = (status: number, detail: string) =>
		new ApiError(status, 'POST', { type: 'about:blank', status, title: 'x', detail });

	it('lists pending invitations with email, role, scope, inviter and expiry', async () => {
		renderTab(Page);
		const list = await screen.findByRole('list', { name: 'Pending invitations' });
		const row = within(list).getByRole('listitem');
		expect(row.textContent).toContain('new@example.com');
		expect(row.textContent).toContain('Contributor');
		expect(row.textContent).toContain('research');
		expect(row.textContent).toContain('Invited by u-1');
		expect(row.textContent).toContain('2026');
		expect(listInvitesMock).toHaveBeenCalledWith(undefined, acme.id);
	});

	it('shows no invitations, and never asks for them, without RoleBindings: Read', async () => {
		renderTab(Page, { me: contributor });
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to view invitations in this organization.');
		expect(screen.queryByRole('form', { name: 'Invite by email' })).toBeNull();
		expect(screen.queryByRole('heading', { name: 'Invitations' })).toBeNull();
		expect(listInvitesMock).not.toHaveBeenCalled();
	});

	it('invites into the whole organization, then tells the inviter to use that exact Google address', async () => {
		renderTab(Page);
		const form = await inviteForm();
		fill(form, '  New@Example.com ');
		fireEvent.change(within(form).getByLabelText('Role'), { target: { value: 'Organization Manager' } });
		fireEvent.submit(form);
		await waitFor(() =>
			expect(inviteMock).toHaveBeenCalledWith(undefined, acme.id, { email: 'New@Example.com', role: 'Organization Manager' })
		);
		const note = await within(form).findByRole('status');
		expect(note.textContent).toContain('sign in with Google using exactly');
		expect(note.textContent).toContain('next sign-in');
		expect(listInvitesMock).toHaveBeenCalledTimes(2);
		expect((within(form).getByLabelText('Email') as HTMLInputElement).value).toBe('');
	});

	it('invites into a project, offering only project roles there', async () => {
		renderTab(Page);
		const form = await inviteForm();
		fireEvent.change(within(form).getByLabelText('Where'), { target: { value: research.id } });
		const options = within(within(form).getByLabelText('Role')).getAllByRole('option').map((o) => o.textContent);
		expect(options).toEqual(['Contributor', 'Secrets Manager', 'Project Manager']);
		fill(form, 'a@b.co');
		fireEvent.submit(form);
		await waitFor(() =>
			expect(inviteMock).toHaveBeenCalledWith(undefined, acme.id, { email: 'a@b.co', role: 'Contributor', project: research.id })
		);
	});

	it('offers Provider Manager and Organization Owner only to a caller who may grant them', async () => {
		const roles = async () =>
			within(within(await inviteForm()).getByLabelText('Role')).getAllByRole('option').map((o) => o.textContent);
		renderTab(Page);
		const admin = await roles();
		expect(admin).not.toContain('Provider Manager');
		expect(admin).not.toContain('Organization Owner');
		expect(admin).toContain('Organization Admin');
		cleanup();
		renderTab(Page, { me: acmeOwner });
		const owner = await roles();
		expect(owner).toContain('Provider Manager');
		expect(owner).toContain('Organization Owner');
	});

	it('refuses an address with no @ before calling the server, and focuses the alert', async () => {
		renderTab(Page);
		const form = await inviteForm();
		fill(form, 'not-an-email');
		fireEvent.submit(form);
		const alert = await within(form).findByRole('alert');
		expect(alert.textContent).toBe('Enter an email address such as person@example.com.');
		await waitFor(() => expect(document.activeElement).toBe(alert));
		expect(inviteMock).not.toHaveBeenCalled();
	});

	it('explains a 409, a 403 and a 422 in the form, focused', async () => {
		renderTab(Page);
		const form = await inviteForm();
		const cases: [number, string, string][] = [
			[409, 'duplicate key', 'That email already has a pending invitation to this role here. Revoke it first to change it.'],
			[403, 'you cannot grant Organization Admin', 'You do not have permission to do that: you cannot grant Organization Admin'],
			[422, 'email must be a plain address', 'The server did not accept that invitation: email must be a plain address']
		];
		for (const [status, detail, shown] of cases) {
			inviteMock.mockRejectedValueOnce(apiError(status, detail));
			fill(form, 'a@b.co');
			fireEvent.submit(form);
			await waitFor(() => expect(within(form).getByRole('alert').textContent).toBe(shown));
			await waitFor(() => expect(document.activeElement).toBe(within(form).getByRole('alert')));
		}
	});

	it('revokes by id, naming the invitation on the button, and reloads', async () => {
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: 'Revoke the invitation of new@example.com as Contributor in research' }));
		await waitFor(() => expect(revokeMock).toHaveBeenCalledWith(undefined, acme.id, pending.id));
		await waitFor(() => expect(listInvitesMock).toHaveBeenCalledTimes(2));
	});

	it('shows a refused revoke beside the list, focused', async () => {
		revokeMock.mockRejectedValue(apiError(403, 'you cannot grant Contributor'));
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: /^Revoke the invitation/ }));
		const alert = await screen.findByText('You do not have permission to do that: you cannot grant Contributor');
		expect(alert.closest('section')?.getAttribute('aria-labelledby')).toBe('org-invitations');
		await waitFor(() => expect(document.activeElement).toBe(alert));
	});
});

describe('invitation email (IMM-2690)', () => {
	const apiError = (status: number, detail: string) =>
		new ApiError(status, 'POST', { type: 'about:blank', status, title: 'x', detail });
	const rowText = async () => (await screen.findByRole('listitem')).textContent;

	it.each([
		['sent', 'Email sent.'],
		['failed', 'The email could not be sent.'],
		['not_configured', 'Email not configured.']
	] as const)('says %s on the row', async (status, text) => {
		listInvitesMock.mockResolvedValue([{ ...pending, email_status: status }]);
		renderTab(Page);
		expect(await rowText()).toContain(text);
	});

	it('says nothing about an invitation made before emails existed', async () => {
		listInvitesMock.mockResolvedValue([{ ...pending, email_status: 'none' }]);
		renderTab(Page);
		const text = await rowText();
		expect(text).not.toContain('Email');
		expect(text).not.toContain('email could not');
	});

	it('offers no Resend where email is not configured', async () => {
		listInvitesMock.mockResolvedValue([{ ...pending, email_status: 'not_configured' }]);
		renderTab(Page);
		await rowText();
		expect(screen.queryByRole('button', { name: /^Resend the email/ })).toBeNull();
		expect(screen.getByRole('button', { name: /^Revoke the invitation/ })).toBeTruthy();
	});

	it('resends by id, naming the invitation on the button, and reloads', async () => {
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: 'Resend the email of the invitation of new@example.com as Contributor in research' }));
		await waitFor(() => expect(resendMock).toHaveBeenCalledWith(undefined, acme.id, pending.id));
		await waitFor(() => expect(listInvitesMock).toHaveBeenCalledTimes(2));
	});

	it('explains a resend refused for pace, beside the list, focused', async () => {
		resendMock.mockRejectedValue(apiError(429, 'slow down'));
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: /^Resend the email/ }));
		const alert = await screen.findByText('That invitation was emailed a moment ago. Wait a minute before sending it again.');
		await waitFor(() => expect(document.activeElement).toBe(alert));
	});

	it('shows any other refused resend with the server text', async () => {
		resendMock.mockRejectedValue(apiError(403, 'you cannot grant Contributor'));
		renderTab(Page);
		fireEvent.click(await screen.findByRole('button', { name: /^Resend the email/ }));
		expect(await screen.findByText('You do not have permission to do that: you cannot grant Contributor')).toBeTruthy();
	});

	it.each([
		['sent', 'We emailed them.'],
		['failed', 'The email could not be sent'],
		['not_configured', 'Email is not configured, so nothing was sent']
	] as const)('after inviting with the status %s the notice says so', async (status, text) => {
		inviteMock.mockResolvedValue({ ...pending, id: 'x', project_id: undefined, email_status: status });
		renderTab(Page);
		const form = await screen.findByRole('form', { name: 'Invite by email' });
		fireEvent.input(within(form).getByLabelText('Email'), { target: { value: 'new@example.com' } });
		fireEvent.submit(form);
		const note = await within(form).findByRole('status');
		expect(note.textContent).toContain(text);
		if (status !== 'sent') expect(note.textContent).not.toContain('We emailed them');
	});
});

describe('a personal organization (IMM-2739)', () => {
	const personalOrg = { ...acme, personal: true };

	const apiForm = () => screen.findByRole('form', { name: 'Invite by email' });

	it('warns about providers and the invite-only gate, and offers only projects and project roles', async () => {
		renderTab(Page, { org: personalOrg, me: acmeOwner });
		const form = await apiForm();
		const note = screen.getByTestId('personal-members-note');
		expect(note.textContent).toContain('spend the providers added');
		expect(note.textContent).toContain('invite-only');
		const where = within(form).getByLabelText('Where') as HTMLSelectElement;
		expect(Array.from(where.options).map((o) => o.textContent)).toEqual(['research']);
		const roles = Array.from((within(form).getByLabelText('Role') as HTMLSelectElement).options).map((o) => o.value);
		expect(roles).not.toContain('Organization Owner');
		expect(roles).toContain('Contributor');
	});

	it('invites into the project, never the whole organization', async () => {
		renderTab(Page, { org: personalOrg, me: acmeOwner });
		const form = await apiForm();
		await fireEvent.input(within(form).getByLabelText('Email'), { target: { value: 'friend@example.com' } });
		await fireEvent.submit(form);
		await waitFor(() => expect(inviteMock).toHaveBeenCalledTimes(1));
		expect(inviteMock.mock.calls[0][2]).toEqual({ email: 'friend@example.com', role: 'Contributor', project: research.id });
	});

	it('cannot invite while the organization has no project', async () => {
		renderTab(Page, { org: personalOrg, me: acmeOwner, projects: [] });
		const form = await apiForm();
		expect((within(form).getByRole('button', { name: 'Invite' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('leaves a team organization as it was: no note, the whole organization offered', async () => {
		renderTab(Page, { me: acmeOwner });
		const form = await apiForm();
		expect(screen.queryByTestId('personal-members-note')).toBeNull();
		const where = within(form).getByLabelText('Where') as HTMLSelectElement;
		expect(Array.from(where.options).map((o) => o.textContent)).toEqual(['Whole organization', 'research']);
	});
});
