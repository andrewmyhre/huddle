import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import { createOrganization, ApiError, type Organization } from '$lib/api';
import OrganizationForm from './OrganizationForm.svelte';

vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	createOrganization: vi.fn()
}));

const createMock = vi.mocked(createOrganization);
const acme: Organization = {
	id: '00000000-0000-4000-8000-000000000002',
	name: 'Acme',
	slug: 'acme',
	created_by: 'u-1',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};
const problem = (status: number, detail: string) => ({ type: 'about:blank', status, title: 'x', detail });

const name = () => screen.getByLabelText('Name') as HTMLInputElement;
const slug = () => screen.getByLabelText('Slug') as HTMLInputElement;
const type = (el: HTMLElement, value: string) => fireEvent.input(el, { target: { value } });
const submit = () => fireEvent.submit(screen.getByRole('form'));

beforeEach(() => {
	vi.clearAllMocks();
	createMock.mockResolvedValue(acme);
});

describe('OrganizationForm', () => {
	it('derives the slug from the name until the slug is edited', async () => {
		render(OrganizationForm);
		await type(name(), 'Acme Inc');
		expect(slug().value).toBe('acme-inc');
		await type(slug(), 'acme');
		await type(name(), 'Acme Incorporated');
		expect(slug().value).toBe('acme');
	});

	it('creates the organization and navigates to it', async () => {
		render(OrganizationForm);
		await type(name(), ' Acme ');
		await submit();
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/orgs/acme'));
		expect(createMock).toHaveBeenCalledWith(undefined, { name: 'Acme', slug: 'acme' });
	});

	it('navigates to the slug the server returned, not the one typed', async () => {
		createMock.mockResolvedValue({ ...acme, slug: 'server-said' });
		render(OrganizationForm);
		await type(name(), 'Acme');
		await submit();
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/orgs/server-said'));
	});

	it('does not call the server for a slug the server would refuse, and says why', async () => {
		render(OrganizationForm);
		await type(name(), 'Acme');
		await type(slug(), 'ac me');
		await submit();
		expect(createMock).not.toHaveBeenCalled();
		expect((await screen.findByRole('alert')).textContent).toBe('Use only lowercase letters, digits and hyphens.');
		expect(slug().getAttribute('aria-invalid')).toBe('true');
		await type(slug(), 'acme-');
		expect((await screen.findByRole('alert')).textContent).toBe('Do not end with a hyphen.');
	});

	it('does not call the server without a name', async () => {
		render(OrganizationForm);
		await type(slug(), 'acme');
		await submit();
		expect(createMock).not.toHaveBeenCalled();
		expect(goto).not.toHaveBeenCalled();
	});

	it('shows a 409 clash as a taken slug, stays on the form and does not navigate', async () => {
		createMock.mockRejectedValue(new ApiError(409, 'POST /api/v1/orgs', problem(409, 'an organization with that slug already exists')));
		render(OrganizationForm);
		await type(name(), 'Acme');
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe('An organization with that slug already exists. Choose another slug.');
		expect(goto).not.toHaveBeenCalled();
		// Usable again after the error.
		expect(name().disabled).toBe(false);
	});

	it('shows a 422 reserved slug with the server reason', async () => {
		createMock.mockRejectedValue(
			new ApiError(422, 'POST /api/v1/orgs', problem(422, 'slug "admin" is reserved: /admin is a path of the app itself'))
		);
		render(OrganizationForm);
		await type(name(), 'Admin');
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe(
			'That slug cannot be used: slug "admin" is reserved: /admin is a path of the app itself'
		);
		expect(goto).not.toHaveBeenCalled();
	});

	it('explains a 403 as needing an owner to add you first', async () => {
		createMock.mockRejectedValue(new ApiError(403, 'POST /api/v1/orgs'));
		render(OrganizationForm);
		await type(name(), 'Acme');
		await submit();
		expect((await screen.findByRole('alert')).textContent).toMatch(/owner must add you first/);
	});

	it('says something went wrong for a network failure', async () => {
		createMock.mockRejectedValue(new TypeError('network'));
		render(OrganizationForm);
		await type(name(), 'Acme');
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe('Something went wrong. Please try again.');
	});

	it('disables the fields and the button while creating', async () => {
		createMock.mockReturnValue(new Promise(() => {}));
		render(OrganizationForm);
		await type(name(), 'Acme');
		await submit();
		await waitFor(() => expect(screen.getByRole('button', { name: 'Creating…' }).hasAttribute('disabled')).toBe(true));
		expect(name().disabled).toBe(true);
	});

	it('offers Cancel only when given a handler', async () => {
		const oncancel = vi.fn();
		const { unmount } = render(OrganizationForm);
		expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
		unmount();
		render(OrganizationForm, { oncancel });
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(oncancel).toHaveBeenCalledTimes(1);
	});
});
