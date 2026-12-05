import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/svelte';

const api = vi.hoisted(() => ({ getMe: vi.fn(), signOut: vi.fn(), listOrganizations: vi.fn(), ensurePersonalOrganization: vi.fn(), listActivity: vi.fn(), listProjects: vi.fn() }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$app/state', async () => ({ page: (await import('$lib/testing/fakePage.svelte')).createFakePage('https://huddle.test/?new=1').page }));
vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	getMe: api.getMe,
	signOut: api.signOut,
	listOrganizations: api.listOrganizations,
	ensurePersonalOrganization: api.ensurePersonalOrganization,
	listActivity: api.listActivity,
	listProjects: api.listProjects
}));

import Page from './+page.svelte';
import { ApiError } from '$lib/api';
import { orgSelection } from '$lib/orgSelection.svelte';
import { goto } from '$app/navigation';

const robin = {
	id: '100000000000000000001',
	name: 'Robin Vale',
	email: 'robin@example.com',
	avatar: 'https://lh3.googleusercontent.com/a/robin',
	roles: [{ role: 'Admin', domain: 'global' }]
};

beforeEach(() => {
	api.getMe.mockReset();
	api.signOut.mockReset();
	api.listOrganizations.mockReset();
	api.listOrganizations.mockResolvedValue([{ id: 'o1', slug: 'acme', name: 'Acme' }]);
	api.ensurePersonalOrganization.mockReset().mockRejectedValue(new ApiError(403));
	api.listActivity.mockReset();
	api.listActivity.mockResolvedValue([]);
	api.listProjects.mockReset();
	api.listProjects.mockResolvedValue([]);
});

describe('landing page: sign-in and first run', () => {
	it('signed out: offers a full-page sign-in link to /auth/google', async () => {
		api.getMe.mockResolvedValue(null);
		render(Page);
		const link = await screen.findByRole('link', { name: 'Sign in with Google' });
		expect(link.getAttribute('href')).toBe('/auth/google');
		// Without this the SvelteKit router would try to render /auth/google
		// itself and never reach the API.
		expect(link.hasAttribute('data-sveltekit-reload')).toBe(true);
	});

	it('signed in: the page is the Sessions dashboard with no avatar menu of its own', async () => {
		api.getMe.mockResolvedValue(robin);
		const { container } = render(Page);
		expect(await screen.findByRole('heading', { level: 1, name: 'Sessions' })).toBeTruthy();
		// One avatar menu, in the side menu footer (IMM-3063): the page has none of its own in the top bar.
		expect(screen.queryByRole('button', { name: /Account menu/ })).toBeNull();
		expect(container.querySelector('header.topbar img.avatar')).toBeNull();
		expect(screen.queryByRole('link', { name: 'Sign in with Google' })).toBeNull();
	});

	it('signed in from a shared link: goes back to the link the visitor was asked to sign in from, once', async () => {
		sessionStorage.setItem('huddle.signInReturn', '/projects/research?tab=files&file=docs%2Fa.md');
		vi.mocked(goto).mockClear();
		api.getMe.mockResolvedValue(robin);
		render(Page);
		await vi.waitFor(() => expect(goto).toHaveBeenCalledWith('/projects/research?tab=files&file=docs%2Fa.md', { replaceState: true }));
		expect(sessionStorage.getItem('huddle.signInReturn')).toBeNull();
	});

	it('an API failure is an error, not a signed-out page', async () => {
		api.getMe.mockRejectedValue(new Error('503'));
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('Could not reach Huddle');
		expect(screen.queryByRole('link', { name: 'Sign in with Google' })).toBeNull();
	});

	describe('first run (IMM-2249)', () => {
		const newcomer = { ...robin, roles: [] };

		it('invites a user with no organization to create one, with their email to give an owner', async () => {
			api.getMe.mockResolvedValue(newcomer);
			api.listOrganizations.mockResolvedValue([]);
			render(Page);
			expect(await screen.findByRole('heading', { name: 'You are not in an organization yet' })).toBeTruthy();
			expect(screen.getByRole('form', { name: 'Create an organization' })).toBeTruthy();
			const section = screen.getByRole('region', { name: 'You are not in an organization yet' });
			expect(section.textContent).toContain('robin@example.com');
			expect(screen.queryByRole('link', { name: /admin/i })).toBeNull();
		});

		describe('ensures the personal organization (IMM-2737)', () => {
			const mine = { id: 'p1', slug: 'u-0123456789ab', name: 'Personal', personal: true, created_by: newcomer.id };
			beforeEach(() => {
				localStorage.clear();
				orgSelection.clear();
				api.getMe.mockResolvedValue(newcomer);
			});

			it('creates it for a user with no organization, selects it, and shows the page, not the create form', async () => {
				api.listOrganizations.mockResolvedValue([]);
				api.ensurePersonalOrganization.mockResolvedValue(mine);
				render(Page);
				expect(await screen.findByRole('region', { name: 'New session' })).toBeTruthy();
				expect(api.ensurePersonalOrganization).toHaveBeenCalledTimes(1);
				expect(orgSelection.selectedID).toBe('p1');
				expect(screen.queryByRole('heading', { name: 'You are not in an organization yet' })).toBeNull();
			});

			it('selects it for a user whose team organization is not a choice they made yet, and keeps a choice they made', async () => {
				api.listOrganizations.mockResolvedValue([{ id: 'o1', slug: 'acme', name: 'Acme' }]);
				api.ensurePersonalOrganization.mockResolvedValue(mine);
				render(Page);
				await screen.findByRole('region', { name: 'New session' });
				expect(orgSelection.selectedID).toBe('p1');
				orgSelection.clear();
				localStorage.setItem('huddle.organization.' + newcomer.id, 'o1');
				api.ensurePersonalOrganization.mockClear();
				render(Page);
				await vi.waitFor(() => expect(api.ensurePersonalOrganization).toHaveBeenCalledTimes(1));
				await vi.waitFor(() => expect(orgSelection.loaded).toBe(true));
				expect(orgSelection.selectedID).toBe('o1');
			});

			it('does not ask again once the user has their own personal organization', async () => {
				api.listOrganizations.mockResolvedValue([mine]);
				render(Page);
				await screen.findByRole('heading', { level: 1, name: 'Sessions' });
				expect(api.ensurePersonalOrganization).not.toHaveBeenCalled();
			});

			it("asks even when the list has another user's personal organization (a project member is not an owner)", async () => {
				api.listOrganizations.mockResolvedValue([{ ...mine, id: 'p2', created_by: 'someone-else' }]);
				api.ensurePersonalOrganization.mockResolvedValue(mine);
				render(Page);
				await screen.findByRole('region', { name: 'New session' });
				expect(api.ensurePersonalOrganization).toHaveBeenCalledTimes(1);
				expect(orgSelection.selectedID).toBe('p1');
			});

			it('a refusal (403) leaves the create form for a user with no organization', async () => {
				api.listOrganizations.mockResolvedValue([]);
				api.ensurePersonalOrganization.mockRejectedValue(new ApiError(403));
				render(Page);
				expect(await screen.findByRole('heading', { name: 'You are not in an organization yet' })).toBeTruthy();
				expect(screen.getByRole('form', { name: 'Create an organization' })).toBeTruthy();
			});

			it('any other failure is an error to retry, not the create form', async () => {
				api.listOrganizations.mockResolvedValue([]);
				api.ensurePersonalOrganization.mockRejectedValue(new ApiError(500));
				render(Page);
				expect((await screen.findByRole('alert')).textContent).toContain('Could not reach Huddle');
				expect(screen.queryByRole('heading', { name: 'You are not in an organization yet' })).toBeNull();
				api.ensurePersonalOrganization.mockResolvedValue(mine);
				await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
				expect(await screen.findByRole('region', { name: 'New session' })).toBeTruthy();
			});

			it('is not tried when the organizations could not be read', async () => {
				api.listOrganizations.mockRejectedValue(new Error('503'));
				render(Page);
				await screen.findByRole('heading', { level: 1, name: 'Sessions' });
				expect(api.ensurePersonalOrganization).not.toHaveBeenCalled();
			});
		});

		it('links a global Admin with no organization to /admin (IMM-2257)', async () => {
			api.getMe.mockResolvedValue({ ...robin, roles: [{ role: 'Admin', domain: 'global' }] });
			api.listOrganizations.mockResolvedValue([]);
			render(Page);
			const link = await screen.findByRole('link', { name: 'Open Settings' });
			expect(link.getAttribute('href')).toBe('/settings');
		});

		it('does not link a user who is not the global Admin to /admin, even an organization Owner', async () => {
			api.getMe.mockResolvedValue({ ...robin, roles: [{ role: 'Organization Owner', domain: 'org:o9' }] });
			api.listOrganizations.mockResolvedValue([]);
			render(Page);
			await screen.findByRole('heading', { name: 'You are not in an organization yet' });
			expect(screen.queryByRole('link', { name: /admin/i })).toBeNull();
		});

		it('is not shown to a user who is in an organization', async () => {
			api.getMe.mockResolvedValue(newcomer);
			render(Page);
			await screen.findByRole('heading', { level: 1, name: 'Sessions' });
			expect(screen.queryByRole('heading', { name: 'You are not in an organization yet' })).toBeNull();
			expect(screen.queryByRole('form')).toBeNull();
		});

		it('is not guessed when the organizations could not be read', async () => {
			api.getMe.mockResolvedValue(newcomer);
			api.listOrganizations.mockRejectedValue(new Error('503'));
			render(Page);
			await screen.findByRole('heading', { level: 1, name: 'Sessions' });
			expect(screen.queryByRole('heading', { name: 'You are not in an organization yet' })).toBeNull();
		});

		it('says so when the account has no verified email', async () => {
			api.getMe.mockResolvedValue({ ...newcomer, email: '' });
			api.listOrganizations.mockResolvedValue([]);
			render(Page);
			expect(await screen.findByText(/no verified email/)).toBeTruthy();
		});
	});
});
