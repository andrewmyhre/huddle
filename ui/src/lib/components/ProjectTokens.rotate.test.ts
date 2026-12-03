import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import Host from '$lib/testing/ProjectTokensRotateHost.svelte';
import {
	listProjectTokens,
	listOrganizationTokens,
	listInstallTokens,
	rotateProjectToken,
	rotateOrganizationToken,
	rotateInstallToken,
	ApiError,
	type ProjectToken
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectTokens: vi.fn(),
		listOrganizationTokens: vi.fn(),
		listInstallTokens: vi.fn(),
		rotateProjectToken: vi.fn(),
		rotateOrganizationToken: vi.fn(),
		rotateInstallToken: vi.fn()
	};
});

const PROJECT = '33333333-3333-4333-8333-333333333333';
const ORG = '44444444-4444-4444-8444-444444444444';
const SECRET = 'hgo_' + 'B'.repeat(43);

const live: ProjectToken = {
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
const expired: ProjectToken = { ...live, id: '66666666-6666-4666-8666-666666666666', name: 'old', status: 'expired', expires_at: '2026-11-02T00:00:00Z' };
const revoked: ProjectToken = { ...live, id: '77777777-7777-4777-8777-777777777777', name: 'gone', status: 'revoked', revoked_at: '2026-11-03T00:00:00Z' };
const rotated: ProjectToken = { ...live, id: '88888888-8888-4888-8888-888888888888', name: 'was', rotated_at: '2026-11-05T00:00:00Z', expires_at: '2026-11-06T00:00:00Z' };
const replacement: ProjectToken = { ...live, id: '99999999-9999-4999-8999-999999999999', name: 'acme-app-2' };

const listP = vi.mocked(listProjectTokens);
const rotP = vi.mocked(rotateProjectToken);

beforeEach(() => {
	vi.clearAllMocks();
	listP.mockResolvedValue([live, expired, revoked, rotated]);
	rotP.mockResolvedValue({ token: replacement, secret: SECRET, previous: { ...live, rotated_at: '2026-11-06T00:00:00Z' } });
});

function row(name: string): HTMLElement {
	const item = screen.getByText(name).closest('li');
	if (!item) throw new Error(`no row for ${name}`);
	return item as HTMLElement;
}

const mount = () => render(Host, { props: { projectID: PROJECT } });

describe('Rotate on the Tokens section (IMM-2842)', () => {
	it('is offered on a live or expired token, not on a revoked one or one already rotated', async () => {
		mount();
		await screen.findByText('acme-app');
		expect(within(row('acme-app')).getByRole('button', { name: 'Rotate' })).toBeTruthy();
		expect(within(row('old')).getByRole('button', { name: 'Rotate' })).toBeTruthy();
		expect(within(row('gone')).queryByRole('button', { name: 'Rotate' })).toBeNull();
		expect(within(row('was')).queryByRole('button', { name: 'Rotate' })).toBeNull();
		// Revoke is still beside it, so Rotate is gated as Revoke is.
		expect(within(row('was')).getByRole('button', { name: 'Revoke' })).toBeTruthy();
	});

	it('asks in the page first, saying the old token keeps working for 24 hours, and Cancel sends nothing', async () => {
		mount();
		await screen.findByText('acme-app');
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Rotate' }));
		const dialog = await screen.findByRole('alertdialog');
		expect(dialog.textContent).toContain('Rotate “acme-app”?');
		expect(dialog.textContent).toContain('keeps working for 24');
		expect(rotP).not.toHaveBeenCalled();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(rotP).not.toHaveBeenCalled();
	});

	it('rotates on confirm, shows the new secret once with Copy, and reloads the list', async () => {
		const writeText = vi.fn().mockResolvedValue(undefined);
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		mount();
		await screen.findByText('acme-app');
		expect(listP).toHaveBeenCalledTimes(1);
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotP).toHaveBeenCalledWith(undefined, PROJECT, live.id));
		const region = await screen.findByRole('region', { name: 'New token secret' });
		expect(region.textContent).toContain('“acme-app-2” replaces “acme-app”');
		expect(region.textContent).toContain('You will not see it again');
		expect(screen.getByTestId('rotate-grace').textContent).toContain('keeps working for 24 hours');
		expect((within(region).getByLabelText('Secret') as HTMLInputElement).value).toBe(SECRET);
		fireEvent.click(within(region).getByRole('button', { name: 'Copy' }));
		await waitFor(() => expect(writeText).toHaveBeenCalledWith(SECRET));
		await waitFor(() => expect(listP).toHaveBeenCalledTimes(2));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		// Done dismisses the secret for good.
		fireEvent.click(within(region).getByRole('button', { name: 'Done' }));
		expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull();
		expect(document.body.textContent).not.toContain(SECRET);
	});

	it('says so when the server answers 409, and shows no secret', async () => {
		rotP.mockRejectedValue(new ApiError(409, 'POST x', { type: 'about:blank', status: 409, title: 'Conflict' }));
		mount();
		await screen.findByText('acme-app');
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		expect((await screen.findByRole('alert')).textContent).toContain('already rotated or revoked');
		expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull();
		expect(screen.queryByRole('alertdialog')).toBeNull();
		// The list on screen was stale, so a 409 reloads it.
		await waitFor(() => expect(listP).toHaveBeenCalledTimes(2));
	});

	it('says the name ran out, not that the token was rotated, when the 409 is the name search', async () => {
		rotP.mockRejectedValue(
			new ApiError(409, 'POST x', {
				type: 'about:blank',
				status: 409,
				title: 'Conflict',
				detail: 'this token has been rotated too many times to pick a free name; revoke the old replacements first'
			})
		);
		mount();
		await screen.findByText('acme-app');
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		const alert = (await screen.findByRole('alert')).textContent ?? '';
		expect(alert).toContain('rotated too many times');
		expect(alert).not.toContain('already rotated or revoked');
		await waitFor(() => expect(listP).toHaveBeenCalledTimes(2));
	});

	it('does not reload the list when the failure is not a 409', async () => {
		rotP.mockRejectedValue(new ApiError(500, "POST x"));
		mount();
		await screen.findByText('acme-app');
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await screen.findByRole('alert');
		expect(listP).toHaveBeenCalledTimes(1);
	});

	it('drops a revealed secret when its section is hidden, as the settings tabs hide it', async () => {
		const { rerender } = render(Host, { props: { projectID: PROJECT, active: true } });
		await screen.findByText('acme-app');
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await screen.findByRole('region', { name: 'New token secret' });
		await rerender({ projectID: PROJECT, active: false });
		await waitFor(() => expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull());
		expect(screen.queryByLabelText('Secret')).toBeNull();
		// Back on the tab, the secret is gone for good.
		await rerender({ projectID: PROJECT, active: true });
		expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull();
	});

	it('rotates an organization token through its own route', async () => {
		vi.mocked(listOrganizationTokens).mockResolvedValue([{ ...live, organization_id: ORG }]);
		vi.mocked(rotateOrganizationToken).mockResolvedValue({ token: { ...replacement, organization_id: ORG }, secret: SECRET, previous: { ...live, organization_id: ORG, rotated_at: '2026-11-06T00:00:00Z' } });
		render(Host, { props: { scope: 'organization', organizationID: ORG } });
		await screen.findByText('acme-app');
		fireEvent.click(screen.getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotateOrganizationToken).toHaveBeenCalledWith(undefined, ORG, live.id));
		expect(rotP).not.toHaveBeenCalled();
		await screen.findByRole('region', { name: 'New token secret' });
	});

	it('rotates an install token through its own route', async () => {
		const inst = { ...live, expires_at: '2026-12-01T00:00:00Z', role: 'Custom' as const };
		vi.mocked(listInstallTokens).mockResolvedValue([inst as never]);
		vi.mocked(rotateInstallToken).mockResolvedValue({ token: { ...replacement, expires_at: '2027-01-01T00:00:00Z' } as never, secret: SECRET, previous: inst as never });
		render(Host, { props: { scope: 'install' } });
		await screen.findByText('acme-app');
		fireEvent.click(screen.getByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotateInstallToken).toHaveBeenCalledWith(undefined, live.id));
		expect(rotP).not.toHaveBeenCalled();
		await screen.findByRole('region', { name: 'New token secret' });
	});
});
