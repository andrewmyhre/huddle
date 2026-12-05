import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/svelte';

const api = vi.hoisted(() => ({ getMe: vi.fn(), listOrganizations: vi.fn(), ensurePersonalOrganization: vi.fn(), listActivity: vi.fn(), listProjects: vi.fn() }));
vi.mock('$app/state', async () => ({ page: (await import('$lib/testing/fakePage.svelte')).fakeRoute.page }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), ...api }));

import Page from './+page.svelte';
import { ApiError } from '$lib/api';
import { goto } from '$app/navigation';
import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import { rememberSignInReturn } from '$lib/signInReturn';

const KEY = 'huddle.signInReturn';
const LINK = '/projects/research?tab=files&file=docs%2Fa.md';
const robin = { id: 'u-1', name: 'Robin', email: 'robin@example.com', avatar: '', roles: [] };
const mine = { id: 'p1', slug: 'u-0123456789ab', name: 'Personal', personal: true, created_by: robin.id };

beforeEach(() => {
	sessionStorage.clear();
	localStorage.clear();
	orgSelection.clear();
	fakeRoute.reset('https://huddle.test/');
	vi.mocked(goto).mockClear();
	api.getMe.mockReset().mockResolvedValue(robin);
	api.listOrganizations.mockReset().mockResolvedValue([mine]);
	api.ensurePersonalOrganization.mockReset().mockRejectedValue(new ApiError(403));
	api.listActivity.mockReset().mockResolvedValue([]);
	api.listProjects.mockReset().mockResolvedValue([]);
});

describe('home page: back to the link a visitor signed in from', () => {
	it('goes back once, from the bare home page sign-in lands on', async () => {
		rememberSignInReturn(LINK);
		render(Page);
		await vi.waitFor(() => expect(goto).toHaveBeenCalledWith(LINK, { replaceState: true }));
		expect(sessionStorage.getItem(KEY)).toBeNull();
	});

	it('makes the personal organization first, then goes back', async () => {
		api.listOrganizations.mockResolvedValue([]);
		api.ensurePersonalOrganization.mockReset().mockResolvedValue(mine);
		rememberSignInReturn(LINK);
		render(Page);
		await vi.waitFor(() => expect(goto).toHaveBeenCalledWith(LINK, { replaceState: true }));
		expect(api.ensurePersonalOrganization.mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(goto).mock.invocationCallOrder[0]);
	});

	it('does not steer another address of the home page, and drops the entry', async () => {
		fakeRoute.reset('https://huddle.test/?session=s1');
		rememberSignInReturn(LINK);
		render(Page);
		await vi.waitFor(() => expect(api.listProjects).toHaveBeenCalled());
		expect(goto).not.toHaveBeenCalledWith(LINK, expect.anything());
		expect(sessionStorage.getItem(KEY)).toBeNull();
	});

	it('leaves a user in no organization on the create form', async () => {
		api.listOrganizations.mockResolvedValue([]);
		rememberSignInReturn(LINK);
		render(Page);
		expect(await screen.findByRole('heading', { name: 'You are not in an organization yet' })).toBeTruthy();
		expect(goto).not.toHaveBeenCalledWith(LINK, expect.anything());
	});
});
