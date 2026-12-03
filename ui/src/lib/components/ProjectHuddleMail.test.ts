import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import ProjectHuddleMail from './ProjectHuddleMail.svelte';
import { ApiError } from '$lib/api';
import { getHuddleMail, setHuddleMail, type ProjectHuddleMail as Mail } from '$lib/api/huddleMail';

vi.mock('$lib/api/huddleMail', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getHuddleMail: vi.fn(), setHuddleMail: vi.fn() };
});

const getMock = vi.mocked(getHuddleMail);
const setMock = vi.mocked(setHuddleMail);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const EMAIL = '/orgs/acme/email';

const mail = (over: Partial<Mail> = {}): Mail => ({
	enabled: false,
	backend: 'ready',
	organization_id: '44444444-4444-4444-8444-444444444444',
	organization_slug: 'acme',
	...over
});

const mount = (props: Record<string, unknown> = {}) => render(ProjectHuddleMail, { projectID: PROJECT, canManage: true, ...props });
const toggle = () => screen.findByRole('switch') as Promise<HTMLInputElement>;

beforeEach(() => {
	vi.clearAllMocks();
	getMock.mockResolvedValue(mail());
	setMock.mockImplementation(async (_c, _p, enabled) => mail({ enabled }));
});
afterEach(cleanup);

describe('ProjectHuddleMail', () => {
	it('is off by default and says what it does, in one line', async () => {
		mount();
		const sw = await toggle();
		expect(sw.checked).toBe(false);
		expect(sw.disabled).toBe(false);
		const about = document.getElementById('huddle-mail-about')!.textContent!;
		expect(about).toMatch(/only Huddle users can receive mail/i);
		expect(about).toMatch(/every send needs approval/i);
		expect(about).toMatch(/organization’s email backend/);
		expect(sw.getAttribute('aria-describedby')).toBe('huddle-mail-about');
		expect(getMock).toHaveBeenCalledWith(undefined, PROJECT);
	});

	it('turns on and off through the API and says when it takes effect', async () => {
		mount();
		const sw = await toggle();
		await fireEvent.click(sw);
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, true));
		expect(await screen.findByText(/Sessions started from now on get it/)).toBeTruthy();
		expect((await toggle()).checked).toBe(true);
		await fireEvent.click(await toggle());
		await waitFor(() => expect(setMock).toHaveBeenLastCalledWith(undefined, PROJECT, false));
		expect(await screen.findByText(/Huddle Mail is off/)).toBeTruthy();
		expect((await toggle()).checked).toBe(false);
	});

	it('shows the server’s refusal and puts the switch back', async () => {
		setMock.mockRejectedValue(new ApiError(422, 'PUT x', { status: 422, title: 'x', detail: 'this organization has no email backend' } as never));
		mount();
		const sw = await toggle();
		await fireEvent.click(sw);
		expect((await screen.findByRole('alert')).textContent).toContain('no email backend');
		expect(sw.checked).toBe(false);
	});

	it('says permission is missing on a 403', async () => {
		setMock.mockRejectedValue(new ApiError(403, 'PUT x', undefined));
		mount();
		await fireEvent.click(await toggle());
		expect((await screen.findByRole('alert')).textContent).toMatch(/do not have permission/);
	});

	it.each([
		['none', /no email backend/],
		['off', /switched off/]
	] as const)('is locked, and says why, with backend %s', async (backend, text) => {
		getMock.mockResolvedValue(mail({ backend }));
		mount({ orgEmailHref: EMAIL });
		const sw = await toggle();
		expect(sw.disabled).toBe(true);
		const why = document.getElementById('huddle-mail-reason')!;
		expect(why.textContent).toMatch(text);
		expect(sw.getAttribute('aria-describedby')).toBe('huddle-mail-reason');
		const link = screen.getByRole('link', { name: /Email settings/ });
		expect(link.getAttribute('href')).toBe(EMAIL);
		await fireEvent.click(sw);
		expect(setMock).not.toHaveBeenCalled();
	});

	it('links to the organization only when the caller may manage it', async () => {
		getMock.mockResolvedValue(mail({ backend: 'none' }));
		mount({ orgEmailHref: null });
		await toggle();
		expect(screen.queryByRole('link')).toBeNull();
		expect(document.getElementById('huddle-mail-reason')!.textContent).toMatch(/administrator/);
	});

	it('lets an enabled project switch off after its backend went away', async () => {
		getMock.mockResolvedValue(mail({ enabled: true, backend: 'none' }));
		mount({ orgEmailHref: EMAIL });
		const sw = await toggle();
		expect(sw.checked).toBe(true);
		expect(sw.disabled).toBe(false);
		expect(document.getElementById('huddle-mail-reason')!.textContent).toMatch(/sends are refused/);
		await fireEvent.click(sw);
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, false));
	});

	it('shows a member who cannot manage the state, with no switch', async () => {
		getMock.mockResolvedValue(mail({ enabled: true }));
		mount({ canManage: false });
		expect((await screen.findByTestId('huddle-mail-state')).textContent).toBe('On');
		expect(screen.queryByRole('switch')).toBeNull();
	});

	it('reports a load failure', async () => {
		getMock.mockRejectedValue(new ApiError(500, 'GET x', undefined));
		mount();
		expect((await screen.findByRole('alert')).textContent).toMatch(/Could not load/);
		expect(screen.queryByRole('switch')).toBeNull();
	});

	it('keeps the phone floor: a 44px switch row and link', async () => {
		const css = (await import('./ProjectHuddleMail.svelte?raw')).default as string;
		expect(css).toMatch(/\.switch\s*{[^}]*min-height:\s*44px/);
		expect(css).toMatch(/\.link\s*{[^}]*min-height:\s*44px/);
	});
});
