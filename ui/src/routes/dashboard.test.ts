import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import { typeMarkdown } from '$lib/components/sessions/editorTestKit';
import { inv } from '$lib/testing/invitationFixtures';
import type { Session, SessionDetail, Me, Project } from '$lib/api';

import { ApiError, projectAccess } from '$lib/api';
import { workflowRunsRegistry } from '$lib/api/workflowRuns';

const api = vi.hoisted(() => ({
	getMe: vi.fn(),
	signOut: vi.fn(),
	listOrganizations: vi.fn(),
	ensurePersonalOrganization: vi.fn(),
	listActivity: vi.fn(),
	listProjects: vi.fn(),
	getSession: vi.fn(),
	listSessionEvents: vi.fn(),
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	createOrganizationProvider: vi.fn(),
	listProjectImages: vi.fn(),
	createSession: vi.fn(),
	stopSession: vi.fn(),
	markSessionRead: vi.fn(),
	getMySettings: vi.fn(),
	listUsers: vi.fn(),
	listProjectFiles: vi.fn(),
	listParticipants: vi.fn(),
	listProjectMembers: vi.fn(),
	listSessionInvitations: vi.fn(),
	// The open session's queued requests: an unmocked call made a real fetch to localhost:3000 (a refused or 404 request
	// whose abort at teardown printed AbortError, and whose latency made the run depend on the machine).
	listRequests: vi.fn()
}));
vi.mock('$app/state', async () => ({ page: (await import('$lib/testing/fakePage.svelte')).fakeRoute.page }));
vi.mock('$app/navigation', async () => {
	const { fakeRoute } = await import('$lib/testing/fakePage.svelte');
	return { goto: vi.fn((to: string, opts?: { replaceState?: boolean }) => fakeRoute.goto(to, opts)) };
});
vi.mock('$lib/api', async (importOriginal) => {
	const actual = await importOriginal<typeof import('$lib/api')>();
	// IMM-3242: the real projectAccess unless a test narrows it.
	return { ...actual, ...api, projectAccess: vi.fn(actual.projectAccess) };
});
// IMM-3240: the real workflowRunsRegistry unless a describe block narrows it (the + menu's Run workflow block does).
vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = await importOriginal<typeof import('$lib/api/workflowRuns')>();
	return { ...actual, workflowRunsRegistry: vi.fn(actual.workflowRunsRegistry) };
});

import Harness from '$lib/testing/DashboardHarness.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import { orgFilter } from '$lib/orgFilter.svelte';
import { newSessionAsk } from '$lib/sessionsStore.svelte';
import { NARROW_QUERY } from '$lib/narrow.svelte';
import { shell } from '$lib/shell.svelte';
import { sessionSort } from '$lib/sessionSortState.svelte';
import { POLL_MS } from '$lib/activity';

const A = '11111111-1111-4111-8111-111111111111';
const B = '22222222-2222-4222-8222-222222222222';
const C = '33333333-3333-4333-8333-333333333333';
const D = '44444444-4444-4444-8444-444444444444';

const me: Me = {
	id: 'u-1',
	name: 'Robin Vale',
	email: 'a@example.com',
	avatar: '',
	roles: [{ role: 'Contributor', domain: 'org:o-1' }],
	multiple_organizations: false
} as Me;

const proj = (o: Partial<Project> = {}): Project =>
	({ id: 'p-1', slug: 'web', name: 'Web', organization_id: 'o-1', organization_slug: 'acme', allowed_providers: null, default: null, created_at: '', updated_at: '', ...o }) as Project;

function conv(id: string, o: Partial<Session> = {}): Session {
	return {
		id,
		title: 'Conv ' + id.slice(0, 2),
		created_by: 'u-1',
		harness: 'claude-agent-sdk',
		provider_id: 'prov-1',
		provider_name: 'Anthropic',
		model: 'claude-3-opus',
		project_id: 'p-1',
		status: 'running',
		summary: { end_reason: '', error_count: 0, errors: [], events: 0, final_answer: '', messages: 0, sub_agents: 0, tool_calls: 0, total_time_ms: 0, turns: 0, wall_time_ms: 0 },
		unattended: false,
		created_at: '2026-11-20T10:00:00Z',
		updated_at: '2026-11-20T10:00:00Z',
		...o
	} as Session;
}
const detail = (id: string, o: Partial<Session> = {}): SessionDetail => ({ session: conv(id, o), messages: [], view: null as never });

/** matchMedia as the narrow query answers it; none of the window's other queries match. Returns a way to change the answer. */
function viewport(narrow: boolean) {
	const listeners = new Set<(e: { matches: boolean }) => void>();
	vi.stubGlobal('matchMedia', (q: string) => ({
		matches: q === NARROW_QUERY && narrow,
		addEventListener: (_: string, fn: (e: { matches: boolean }) => void) => q === NARROW_QUERY && listeners.add(fn),
		removeEventListener: (_: string, fn: (e: { matches: boolean }) => void) => listeners.delete(fn)
	}));
	return (to: boolean) => listeners.forEach((fn) => fn({ matches: to }));
}

/** Make the tab hidden or visible and tell the page. */
function setVisibility(state: 'hidden' | 'visible') {
	Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
	document.dispatchEvent(new Event('visibilitychange'));
}

const anthropic = { id: 'prov-1', name: 'Anthropic', accepts_temperature: false, models: ['claude-3-opus'] };

beforeEach(() => {
	newSessionAsk.pending = false;
	vi.clearAllMocks();
	localStorage.clear();
	orgSelection.clear();
	orgFilter.reset();
	fakeRoute.reset('https://huddle.test/?new=1');
	api.getMe.mockResolvedValue(me);
	api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }]);
	// Refused (403): these tests are about a user with a team organization, not the first run (IMM-2737).
	api.ensurePersonalOrganization.mockReset().mockRejectedValue(new ApiError(403));
	api.listProjects.mockResolvedValue([proj()]);
	api.listActivity.mockResolvedValue([]);
	api.listSessionInvitations.mockReset().mockResolvedValue([]);
	api.listRequests.mockReset().mockResolvedValue({ requests: [], truncated: false });
	api.getSession.mockImplementation(async (_c: unknown, _p: string, id: string) => detail(id));
	api.listSessionEvents.mockResolvedValue({ events: [], next_after_seq: 0 });
	api.listSessionPage.mockResolvedValue({ sessions: [] });
	api.listProjectProviders.mockResolvedValue({ providers: [anthropic], default: null });
	api.listProjectImages.mockResolvedValue({ images: [{ id: 's', name: 'Stock', description: '', reference: 'r', builtin: true, default: true, allowed_by: '', allowed_at: '' }], default_image_id: 's' });
	api.createSession.mockResolvedValue(conv(D));
	api.stopSession.mockResolvedValue(detail(A, { status: 'stopped' }));
	api.markSessionRead.mockResolvedValue(0);
	api.getMySettings.mockResolvedValue({ display: { messages: true, thoughts: true, tool_uses: true, hooks: true }, updated_at: null });
	api.listUsers.mockResolvedValue([]);
	api.listParticipants.mockResolvedValue({
		participants: [
			{ user_id: 'u-me', role: 'owner', state: 'joined', invited_by: '', invited_at: '2026-11-20T10:00:00Z', joined_at: '2026-11-20T10:00:00Z' },
			{ user_id: 'u-bo', role: 'participant', state: 'joined', invited_by: 'u-me', invited_at: '2026-11-20T10:00:00Z', joined_at: '2026-11-20T10:01:00Z' },
			{ user_id: 'u-cy', role: 'participant', state: 'invited', invited_by: 'u-me', invited_at: '2026-11-20T10:00:00Z', joined_at: null }
		],
		you: { state: 'joined', can_invite: true, can_manage: true }
	});
	api.listProjectMembers.mockResolvedValue(['u-me', 'u-bo', 'u-cy', 'u-di']);
	api.listProjectFiles.mockResolvedValue({ path: '', truncated: false, entries: [{ name: 'notes.md', kind: 'file', size: 4, mod_time: '2026-11-19T10:00:00Z' }, { name: 'docs', kind: 'dir', size: 0, mod_time: '2026-11-19T10:00:00Z' }] });
});
afterEach(() => {
	cleanup();
	orgSelection.clear();
	setVisibility('visible');
	vi.useRealTimers();
	vi.unstubAllGlobals();
});

const fourRows = () => [
	row({ id: A, title: 'Idle one', status: 'idle', state: 'idle', updated_at: '2026-11-20T10:09:00Z' }),
	row({ id: B, title: 'Working one', updated_at: '2026-11-20T10:08:00Z' }),
	row({ id: C, title: 'Needs one', state: 'waiting', waiting: true, updated_at: '2026-11-20T10:01:00Z' }),
	row({ id: D, title: 'Unread one', status: 'idle', state: 'idle', unread: true, updated_at: '2026-11-20T10:02:00Z' })
];

/** The sessions list in the left pane (IMM-2939): always there, so "opening" it is finding it. */
const openPopout = async () => screen.findByRole('complementary', { name: 'Sessions' });
const ready = async () => {
	const pane = await openPopout();
	await waitFor(() => expect(within(pane).queryByText('Loading sessions…')).toBeNull());
	return pane;
};
const titles = () => Array.from(document.querySelectorAll('[data-testid="left-pane"] li[data-id] .name')).map((t) => t.textContent);

describe('the first-run user', () => {
	it('is shown the create form, and nothing is polled for sessions', async () => {
		api.listOrganizations.mockResolvedValue([]);
		render(Harness);
		await screen.findByRole('heading', { name: 'You are not in an organization yet' });
		expect(screen.queryByRole('list', { name: 'Open sessions' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'New Session' })).toBeNull();
		expect(api.listActivity).not.toHaveBeenCalled();
		expect(api.listProjects).not.toHaveBeenCalled();
	});
});

describe('the first run in the personal organization (IMM-2737)', () => {
	const personal = { id: 'o-p', slug: 'u-0123456789ab', name: 'Personal', personal: true, created_by: 'u-1' };
	const general = proj({ id: 'p-g', slug: 'general', name: 'General', organization_id: 'o-p', organization_slug: 'u-0123456789ab' });
	beforeEach(() => {
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Organization Owner', domain: 'org:o-p' }] });
		api.listOrganizations.mockResolvedValue([personal]);
		api.listProjects.mockResolvedValue([general]);
	});

	it('with a default at some tier, shows the New session composer for General and no model setup', async () => {
		api.listProjectProviders.mockResolvedValue({ providers: [anthropic], default: { provider_id: 'prov-1', model: 'claude-3-opus' } });
		render(Harness);
		expect(await screen.findByRole('region', { name: 'New session composer' })).toBeTruthy();
		expect(screen.queryByText(/No model is set up/)).toBeNull();
		expect(api.listProjectProviders).toHaveBeenCalledWith(expect.anything(), 'p-g');
	});

	it('with no model at any tier, says so and offers the provider form, creating the provider in the personal organization', async () => {
		api.listProjectProviders.mockResolvedValueOnce({ providers: [], default: null }).mockResolvedValue({ providers: [anthropic], default: null });
		api.createOrganizationProvider.mockResolvedValue({ id: 'prov-1' });
		render(Harness);
		expect(await screen.findByText('No model is set up: ask the Admin, or add your own provider.')).toBeTruthy();
		expect(screen.queryByRole('region', { name: 'New session composer' })).toBeNull();
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Mine' } });
		await fireEvent.input(screen.getByLabelText('Credential'), { target: { value: 'sk-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		await waitFor(() => expect(api.createOrganizationProvider).toHaveBeenCalledWith(undefined, 'o-p', expect.objectContaining({ name: 'Mine', credential: 'sk-1' })));
		// The choices are read again, and with a provider the composer replaces the setup.
		expect(await screen.findByRole('region', { name: 'New session composer' })).toBeTruthy();
		expect(screen.queryByText(/No model is set up/)).toBeNull();
	});

	it('a refused provider keeps the form, with the reason', async () => {
		api.listProjectProviders.mockResolvedValue({ providers: [], default: null });
		api.createOrganizationProvider.mockRejectedValue(new ApiError(409, 'POST', { type: 'about:blank', title: 'Conflict', status: 409, detail: 'name taken' }));
		render(Harness);
		await screen.findByRole('heading', { name: 'No model is set up' });
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Mine' } });
		await fireEvent.input(screen.getByLabelText('Credential'), { target: { value: 'sk-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		expect((await screen.findByRole('alert')).textContent).toContain('name taken');
		expect(screen.getByRole('heading', { name: 'No model is set up' })).toBeTruthy();
	});

	it('re-reads /me after ensure, so a user whose first /me had no roles can start a session in General (IMM-2737)', async () => {
		// /me has no roles until ensure has made the personal organization and bound the user as its Owner.
		let ensured = false;
		api.getMe.mockReset().mockImplementation(async () => ({ ...me, roles: ensured ? [{ role: 'Organization Owner', domain: 'org:o-p' }] : [] }));
		api.listOrganizations.mockResolvedValue([]);
		api.ensurePersonalOrganization.mockReset().mockImplementation(async () => {
			ensured = true;
			return personal;
		});
		api.listProjectProviders.mockResolvedValue({ providers: [anthropic], default: { provider_id: 'prov-1', model: 'claude-3-opus' } });
		render(Harness);
		expect(await screen.findByRole('region', { name: 'New session composer' })).toBeTruthy();
		// The page and the shell's services each read /me once before ensure and once after.
		expect(api.getMe).toHaveBeenCalledTimes(4);
	});

	it("shows no setup form in another user's personal organization, where the caller is only a project member", async () => {
		const shared = { ...personal, created_by: 'u-2' };
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Contributor', domain: 'p-g' }, { role: 'Organization Owner', domain: 'org:o-1' }] });
		api.listOrganizations.mockResolvedValue([shared, { id: 'o-1', slug: 'acme', name: 'Acme' }]);
		localStorage.setItem('huddle.organization.u-1', 'o-p');
		api.listProjectProviders.mockResolvedValue({ providers: [], default: null });
		render(Harness);
		expect(await screen.findByText(/This project has no providers it may use/)).toBeTruthy();
		expect(screen.queryByText(/No model is set up/)).toBeNull();
		expect(screen.queryByRole('button', { name: 'Add provider' })).toBeNull();
	});

	it('a team organization with no provider keeps the Provider Manager message, not the setup form (a member cannot add one)', async () => {
		api.getMe.mockResolvedValue(me);
		api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }]);
		api.listProjects.mockResolvedValue([proj()]);
		api.listProjectProviders.mockResolvedValue({ providers: [], default: null });
		render(Harness);
		expect(await screen.findByText(/This project has no providers it may use/)).toBeTruthy();
		expect(screen.queryByText(/No model is set up/)).toBeNull();
	});
});

describe('the dashboard (IMM-2496, IMM-2600)', () => {
	it('is the landing page: the sessions list is the left pane, the selected session fills the main pane, and the New session form shows when none is selected', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const pane = await ready();
		expect(within(pane).getAllByRole('link').length).toBeGreaterThan(3);
		expect(document.getElementById('sessions-panel')).toBeNull();
		// Nothing selected: the New session form is the main area's empty state (IMM-2594).
		const stage = screen.getByRole('region', { name: 'Selected session' });
		expect(await within(stage).findByRole('region', { name: 'New session' })).toBeTruthy();
		expect(screen.queryByText('Select a session, or start a new one.')).toBeNull();
	});

	it('reads the open statuses twice: the shared list (menu, palette, title) and the pane\'s own list (IMM-2947)', async () => {
		render(Harness);
		await ready();
		const lists = api.listActivity.mock.calls.filter((c) => !c[1]?.session_id && !c[1]?.status.includes('failed'));
		expect(lists).toHaveLength(2);
		for (const l of lists) expect(l[1]).toMatchObject({ status: ['running', 'queued', 'idle'], mine: true });
	});

	it('stops polling when the page and the menu go', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		const view = render(Harness);
		await ready();
		const calls = api.listActivity.mock.calls.length;
		view.unmount();
		await vi.advanceTimersByTimeAsync(POLL_MS * 4);
		expect(api.listActivity.mock.calls.length).toBe(calls);
	});
});

describe('the tab title (IMM-2577)', () => {
	it('is plain with nothing selected, then marks the open session as working, as waiting, and clears when it idles', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await ready();
		expect(document.title).toBe('Huddle');
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		await waitFor(() => expect(document.title).toBe('● Huddle'));
		api.listActivity.mockResolvedValue(fourRows().map((r) => (r.id === B ? row({ ...r, state: 'waiting', waiting: true }) : r)));
		await vi.advanceTimersByTimeAsync(POLL_MS + 50);
		await waitFor(() => expect(document.title).toBe('! Huddle'));
		api.listActivity.mockResolvedValue(fourRows().map((r) => (r.id === B ? row({ ...r, status: 'idle', state: 'idle' }) : r)));
		await vi.advanceTimersByTimeAsync(POLL_MS + 50);
		await waitFor(() => expect(document.title).toBe('Huddle'));
	});

	it('keeps up while the tab is hidden: a slow poll of the open session moves the title, and the normal poll returns on show', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		api.listActivity.mockResolvedValue(fourRows());
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		render(Harness);
		await ready();
		await waitFor(() => expect(document.title).toBe('● Huddle'));
		api.listActivity.mockResolvedValue([row({ id: B, title: 'Working one', state: 'waiting', waiting: true })]);
		setVisibility('hidden');
		await vi.advanceTimersByTimeAsync(30_000 + 100);
		await waitFor(() => expect(document.title).toBe('! Huddle'));
		expect(api.listActivity).toHaveBeenCalledWith(undefined, expect.objectContaining({ session_id: B, limit: 1 }), expect.anything());
		setVisibility('visible');
		await waitFor(() => expect(api.listActivity).toHaveBeenLastCalledWith(undefined, expect.objectContaining({ limit: 200 }), expect.anything()));
	});

	it('says how many invitations wait (IMM-2609), over the open session marker, also while the tab is hidden, and clears when they are answered', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		api.listActivity.mockResolvedValue(fourRows());
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		render(Harness);
		await ready();
		await waitFor(() => expect(document.title).toBe('● Huddle'));
		api.listSessionInvitations.mockResolvedValue([inv('i-1')]);
		await vi.advanceTimersByTimeAsync(POLL_MS + 50);
		await waitFor(() => expect(document.title).toBe('! 1 invitation'));
		api.listActivity.mockResolvedValue([row({ id: B, title: 'Working one' })]);
		setVisibility('hidden');
		api.listSessionInvitations.mockResolvedValue([inv('i-1'), inv('i-2')]);
		await vi.advanceTimersByTimeAsync(30_000 + 100);
		await waitFor(() => expect(document.title).toBe('! 2 invitations'));
		api.listActivity.mockResolvedValue(fourRows());
		setVisibility('visible');
		api.listSessionInvitations.mockResolvedValue([]);
		await vi.advanceTimersByTimeAsync(POLL_MS + 50);
		await waitFor(() => expect(document.title).toBe('● Huddle'));
	});

	it('shows the same word on the list row as the title marks', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		render(Harness);
		await ready();
		await waitFor(() => expect(document.title).toBe('! Huddle'));
		const rows = Array.from(document.querySelectorAll('[data-testid="left-pane"] li[data-id]'));
		// The row shows a pip, not the word (IMM-2859); the pip is named for the state.
		expect(rows.find((li) => li.querySelector('.name')?.textContent === 'Needs one')!.querySelector('.pip')!.getAttribute('aria-label')).toBe('Needs input');
	});
});

describe('selection and the URL', () => {
	it('selecting a row puts its id in the URL and shows that session in the main area', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await ready();
		await fireEvent.click(screen.getByRole('link', { name: /Working one/ }));
		expect(goto).toHaveBeenCalledWith(`/?session=${B}`, expect.anything());
		expect(fakeRoute.href).toBe(`https://huddle.test/?session=${B}`);
		const stage = screen.getByRole('region', { name: 'Selected session' });
		expect(await within(stage).findByRole('region', { name: 'Session' })).toBeTruthy();
		// Looked up in the row's project, under the row's organization.
		expect(api.getSession).toHaveBeenCalledWith(expect.anything(), 'p-1', B);
		// The popout closed on the choice; reopened, it marks the open session.
		await openPopout();
		const current = screen.getAllByRole('link').filter((a) => a.getAttribute('aria-current') === 'true');
		expect(current).toHaveLength(1);
		expect(current[0].textContent).toContain('Working one');
	});

	it('opens the session a pasted or reloaded URL names', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const stage = await screen.findByRole('region', { name: 'Selected session' });
		expect(await within(stage).findByRole('region', { name: 'Session' })).toBeTruthy();
		expect(api.getSession).toHaveBeenCalledWith(expect.anything(), 'p-1', C);
		await ready();
		expect(screen.getAllByRole('link').filter((a) => a.getAttribute('aria-current') === 'true')[0].textContent).toContain('Needs one');
	});

	it('shows the project\'s Chat and Files tabs in the open session\'s header, not a status pip (IMM-2550)', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const stage = await screen.findByRole('region', { name: 'Selected session' });
		const session = await within(stage).findByRole('region', { name: 'Session' });
		// In the page bar at every width, with the title (IMM-2668); the thread has no tab bar of its own.
		expect(within(session).queryByRole('navigation', { name: 'Project' })).toBeNull();
		const nav = within(document.querySelector('header.topbar') as HTMLElement).getByRole('navigation', { name: 'Project' });
		expect(within(nav).getAllByRole('link').map((a) => a.textContent?.trim())).toEqual(['Chat', 'Files', expect.stringMatching(/^Participants/)]);
		expect(session.querySelector('.status')).toBeNull();
	});

	it('follows Back and Forward: the main area changes with the URL', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await ready();
		await fireEvent.click(screen.getByRole('link', { name: /Working one/ }));
		await screen.findByRole('region', { name: 'Session' });
		fakeRoute.back();
		expect(await screen.findByRole('region', { name: 'New session' })).toBeTruthy();
		fakeRoute.forward();
		expect(await screen.findByRole('region', { name: 'Session' })).toBeTruthy();
	});

	it('ignores a session parameter that is not an id: it is a bare /, so the first session opens instead', async () => {
		fakeRoute.reset('https://huddle.test/?session=nope');
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`));
		expect(api.getSession).not.toHaveBeenCalledWith(expect.anything(), 'p-1', 'nope');
	});

	it('shows an ended session the URL names, found by id, though it is not in the list', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		api.listActivity.mockImplementation(async (_c: unknown, q: { session_id?: string }) =>
			q.session_id === A ? [row({ id: A, status: 'stopped', state: 'stopped' })] : [row({ id: B, title: 'Other' })]
		);
		render(Harness);
		expect(await screen.findByRole('region', { name: 'Session' })).toBeTruthy();
		expect(api.getSession).toHaveBeenCalledWith(expect.anything(), 'p-1', A);
	});

	it('says so for a session nobody can read', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		api.listActivity.mockResolvedValue([]);
		render(Harness);
		expect((await screen.findByText(/was not found, or you do not have access/)).getAttribute('role')).toBe('alert');
		expect(api.getSession).not.toHaveBeenCalled();
	});

	it('keeps the session up when its row leaves the list (it ended)', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await ready();
		await fireEvent.click(screen.getByRole('link', { name: /Working one/ }));
		await screen.findByRole('region', { name: 'Session' });
		api.listActivity.mockResolvedValue([row({ id: A, title: 'Idle one', status: 'idle', state: 'idle', unread: true })]);
		await vi.advanceTimersByTimeAsync(POLL_MS + 50);
		await openPopout();
		await waitFor(() => expect(titles()).toEqual(['Idle one']));
		expect(screen.getByRole('region', { name: 'Session' })).toBeTruthy();
	});
});

describe('the main area follows the selection', () => {
	it('shows each selected session in turn, not the first one again', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await ready();
		await fireEvent.click(screen.getByRole('link', { name: /Working one/ }));
		expect((await screen.findByRole('heading', { name: 'Conv 22' })).tagName).toBe('H2');
		await openPopout();
		await fireEvent.click(screen.getByRole('link', { name: /Needs one/ }));
		expect(await screen.findByRole('heading', { name: 'Conv 33' })).toBeTruthy();
		expect(screen.queryByRole('heading', { name: 'Conv 22' })).toBeNull();
	});

	it('does not say a session is missing while it is still being looked up', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		let release: (v: unknown[]) => void = () => {};
		api.listActivity.mockImplementation((_c: unknown, q: { session_id?: string }) => (q.session_id ? new Promise((r) => (release = r)) : Promise.resolve([row({ id: B })])));
		render(Harness);
		expect(await screen.findByText('Loading the session…')).toBeTruthy();
		expect(screen.queryByText(/was not found/)).toBeNull();
		// The look-up starts once both lists have answered (IMM-2947: the pane's holds sessions the shared one does not).
		await waitFor(() => expect(api.listActivity.mock.calls.some((c) => c[1]?.session_id)).toBe(true));
		expect(screen.queryByText(/was not found/)).toBeNull();
		release([]);
		expect(await screen.findByText(/was not found/)).toBeTruthy();
	});

	it('looks a session up by id once, not at every poll', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		api.listActivity.mockImplementation(async (_c: unknown, q: { session_id?: string }) => (q.session_id ? [] : [row({ id: B })]));
		render(Harness);
		await screen.findByText(/was not found/);
		await vi.advanceTimersByTimeAsync(POLL_MS * 3 + 100);
		const lookups = api.listActivity.mock.calls.filter((c) => c[1]?.session_id === A);
		expect(lookups).toHaveLength(1);
		expect(api.listActivity.mock.calls.length).toBeGreaterThan(3);
	});
});

describe('the New session page organization link (IMM-2715, IMM-2756)', () => {
	const multiOrg = () => {
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Contributor', domain: 'org:o-1' }, { role: 'Contributor', domain: 'org:o-2' }], multiple_organizations: true } as Me);
		api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }, { id: 'o-2', slug: 'bolt', name: 'Bolt' }]);
		api.listProjects.mockResolvedValue([proj(), proj({ id: 'p-2', slug: 'api', name: 'Api', organization_id: 'o-2', organization_slug: 'bolt' })]);
		localStorage.setItem('huddle.organization.u-1', 'o-1');
	};
	const stageForm = async () => within(await within(await screen.findByRole('region', { name: 'Selected session' })).findByRole('region', { name: 'New session' }));
	const options = (f: ReturnType<typeof within>) => [...(f.getByLabelText('Project') as HTMLSelectElement).options].map((o) => o.textContent);
	const pickOrg = async (f: ReturnType<typeof within>, name: string) => {
		await fireEvent.click(await f.findByRole('button', { name: /^Organization:/ }));
		await fireEvent.click(f.getByRole('option', { name }));
	};

	it('sits above the form, starts at the main menu organization and offers its projects only', async () => {
		multiOrg();
		render(Harness);
		const f = await stageForm();
		expect(await f.findByRole('button', { name: 'Organization: Acme' })).toBeTruthy();
		expect(options(f)).toEqual(['Web']);
	});

	it('picks one organization, never All Organizations, and so lists that organization\'s projects', async () => {
		multiOrg();
		render(Harness);
		const f = await stageForm();
		await fireEvent.click(await f.findByRole('button', { name: /^Organization:/ }));
		expect(within(f.getByRole('listbox', { name: 'Organizations' })).getAllByRole('option').map((o) => o.textContent?.replace('✓', '').trim())).toEqual(['Acme', 'Bolt']);
		expect(f.queryByRole('option', { name: 'All Organizations' })).toBeNull();
		await fireEvent.click(f.getByRole('option', { name: 'Bolt' }));
		expect(await f.findByRole('button', { name: 'Organization: Bolt' })).toBeTruthy();
		expect(options(f)).toEqual(['Api']);
	});

	it('picks from the keyboard', async () => {
		multiOrg();
		render(Harness);
		const f = await stageForm();
		await fireEvent.click(await f.findByRole('button', { name: /^Organization:/ }));
		const box = f.getByRole('combobox', { name: 'Filter organizations' });
		await fireEvent.input(box, { target: { value: 'bo' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(await f.findByRole('button', { name: 'Organization: Bolt' })).toBeTruthy();
	});

	it('does not change the main menu organization, and is not stored', async () => {
		multiOrg();
		render(Harness);
		const f = await stageForm();
		await pickOrg(f, 'Bolt');
		expect(orgSelection.selected?.id).toBe('o-1');
		expect(localStorage.getItem('huddle.organization.u-1')).toBe('o-1');
		expect(localStorage.getItem('huddle.orgfilter.u-1')).toBeNull();
	});

	it('starts at the main menu organization again each time the page opens', async () => {
		multiOrg();
		const first = render(Harness);
		await pickOrg(await stageForm(), 'Bolt');
		first.unmount();
		cleanup();
		render(Harness);
		expect(await (await stageForm()).findByRole('button', { name: 'Organization: Acme' })).toBeTruthy();
	});
});

describe('New session on the Sessions page (IMM-2594)', () => {
	// An ask is what the page's New session link makes (it sets `pending`); the page acts on it once the projects are known.
	const ask = async () => {
		await waitFor(() => expect(api.listProjects).toHaveBeenCalled());
		newSessionAsk.pending = true;
	};
	const form = async () => within(await within(await screen.findByRole('region', { name: 'Selected session' })).findByRole('region', { name: 'New session' }));
	const stage = () => screen.getByRole('region', { name: 'Selected session' });

	it('is in the main area with no session selected: the message and Project, Advanced options collapsed, no Organization, no dialog', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const f = await form();
		expect(await f.findByLabelText('First message')).toBeTruthy();
		expect(f.getByLabelText('Project')).toBeTruthy();
		expect(f.queryByLabelText('Organization')).toBeNull();
		expect(f.getByRole('button', { name: /Advanced options/ }).getAttribute('aria-expanded')).toBe('false');
		expect(f.queryByLabelText('Provider')).toBeNull();
		expect(screen.queryByRole('dialog', { name: 'New session' })).toBeNull();
	});

	it('starts a session from the inline form, selects it and shows it in its place', async () => {
		render(Harness);
		const f = await form();
		await typeMarkdown(await f.findByLabelText('First message'), 'hello');
		const startBtn = f.getByRole('button', { name: 'Start session' }) as HTMLButtonElement;
		await waitFor(() => expect(startBtn.disabled).toBe(false));
		await fireEvent.click(startBtn);
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${D}`));
		expect(api.createSession.mock.calls[0][1]).toBe('p-1');
		expect(await within(stage()).findByRole('region', { name: 'Session' })).toBeTruthy();
		expect(within(stage()).queryByRole('region', { name: 'New session' })).toBeNull();
		expect(api.getSession).toHaveBeenCalledWith(expect.anything(), 'p-1', D);
	});

	it('is not shown while a session is selected', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
		expect(screen.queryByRole('region', { name: 'New session' })).toBeNull();
	});

	it('offers only the selected organization\'s projects', async () => {
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Contributor', domain: 'org:o-1' }, { role: 'Contributor', domain: 'org:o-2' }] });
		api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }, { id: 'o-2', slug: 'beta', name: 'Beta' }]);
		api.listProjects.mockResolvedValue([proj(), proj({ id: 'p-2', slug: 'docs', name: 'Docs', organization_id: 'o-2', organization_slug: 'beta' })]);
		orgSelection.load('u-1', [{ id: 'o-1', slug: 'acme', name: 'Acme' } as never, { id: 'o-2', slug: 'beta', name: 'Beta' } as never]);
		orgSelection.select('o-2');
		render(Harness);
		const select = (await (await form()).findByLabelText('Project')) as HTMLSelectElement;
		expect(Array.from(select.options).map((o) => o.textContent)).toEqual(['Docs']);
	});

	it('offers only projects the caller can start a session in', async () => {
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Contributor', domain: 'p-2' }] });
		api.listProjects.mockResolvedValue([proj({ id: 'p-1', name: 'Web' }), proj({ id: 'p-2', slug: 'api', name: 'API' })]);
		render(Harness);
		const select = (await (await form()).findByLabelText('Project')) as HTMLSelectElement;
		expect(Array.from(select.options).map((o) => o.textContent)).toEqual(['API']);
	});

	it('says so while the projects load, and when they could not be read', async () => {
		api.listProjects.mockReturnValue(new Promise(() => {}));
		const first = render(Harness);
		expect((await within(await screen.findByRole('region', { name: 'Selected session' })).findByRole('status')).textContent).toBe('Loading…');
		first.unmount();
		api.listProjects.mockRejectedValue(new Error('503'));
		render(Harness);
		expect((await screen.findByText(/New session form is unavailable/)).getAttribute('role')).toBe('alert');
	});

	it('acts on nothing until the projects have been read', async () => {
		api.listProjects.mockReturnValue(new Promise(() => {}));
		render(Harness);
		await ask();
		await Promise.resolve();
		expect(newSessionAsk.pending).toBe(true);
	});

	it('does not wait forever when no project allows the caller to start a session: the ask is dropped', async () => {
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Secrets Manager', domain: 'org:o-1' }] });
		render(Harness);
		await ask();
		await waitFor(() => expect(newSessionAsk.pending).toBe(false));
		expect(screen.queryByRole('dialog', { name: 'New session' })).toBeNull();
	});

	it('acts on an ask made before the page mounted (New session from another page), once the projects load', async () => {
		newSessionAsk.pending = true;
		render(Harness);
		const field = await (await form()).findByLabelText('First message');
		await waitFor(() => expect(document.activeElement).toBe(field));
		expect(newSessionAsk.pending).toBe(false);
	});

	it('does not refocus for an ask it already answered', async () => {
		newSessionAsk.pending = false;
		render(Harness);
		const field = await (await form()).findByLabelText('First message');
		await new Promise((r) => setTimeout(r, 300));
		expect(document.activeElement).not.toBe(field);
	});

	it('does not act while a session is still selected (the navigation has not landed)', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
		newSessionAsk.pending = true;
		await new Promise((r) => setTimeout(r, 50));
		expect(newSessionAsk.pending).toBe(true);
		expect(screen.queryByRole('dialog', { name: 'New session' })).toBeNull();
	});

	it('refreshes the list at once when a session starts, not at the next poll', async () => {
		render(Harness);
		const f = await form();
		await typeMarkdown(await f.findByLabelText('First message'), 'hello');
		const before = api.listActivity.mock.calls.length;
		const startBtn = f.getByRole('button', { name: 'Start session' }) as HTMLButtonElement;
		await waitFor(() => expect(startBtn.disabled).toBe(false));
		await fireEvent.click(startBtn);
		await waitFor(() => expect(api.createSession).toHaveBeenCalled());
		await waitFor(() => expect(api.listActivity.mock.calls.length).toBeGreaterThan(before));
	});
});

describe('marking the open session read (IMM-2538)', () => {
	const events = (...seqs: number[]) => ({ events: seqs.map((seq) => ({ seq, kind: 'message' })), next_after_seq: Math.max(...seqs), has_more: false });
	const open = async (id = B) => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		fakeRoute.reset(`https://huddle.test/?session=${id}`);
		// A lookup by id answers with that session only: the list is on screen, and a duplicate row would break its keyed each.
		api.listActivity.mockImplementation(async (_c: unknown, q: { session_id?: string }) => fourRows().filter((r) => !q.session_id || r.id === q.session_id));
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
	};

	it('sends the seq of the last event shown, in the session\'s project, once the history has loaded', async () => {
		api.listSessionEvents.mockResolvedValue(events(1, 2, 3));
		await open();
		await vi.advanceTimersByTimeAsync(700);
		expect(api.markSessionRead).toHaveBeenCalledTimes(1);
		expect(api.markSessionRead).toHaveBeenCalledWith(expect.anything(), 'p-1', B, 3);
	});

	it('sends nothing for a session with no events', async () => {
		await open();
		await vi.advanceTimersByTimeAsync(2500);
		expect(api.markSessionRead).not.toHaveBeenCalled();
	});

	it('moves the marker again as events arrive while it is shown, and never repeats a seq', async () => {
		api.listSessionEvents.mockResolvedValueOnce(events(1, 2)).mockResolvedValue(events(7));
		await open();
		await vi.advanceTimersByTimeAsync(700);
		expect(api.markSessionRead.mock.calls.map((c) => c[3])).toEqual([2]);
		await vi.advanceTimersByTimeAsync(POLL_MS * 3);
		expect(api.markSessionRead.mock.calls.map((c) => c[3])).toEqual([2, 7]);
		await vi.advanceTimersByTimeAsync(POLL_MS * 5);
		expect(api.markSessionRead.mock.calls.map((c) => c[3])).toEqual([2, 7]);
	});

	it('sends nothing while the tab is hidden, and catches up when it shows again', async () => {
		api.listSessionEvents.mockResolvedValue(events(1, 2, 3));
		setVisibility('hidden');
		await open();
		await vi.advanceTimersByTimeAsync(2500);
		expect(api.markSessionRead).not.toHaveBeenCalled();
		setVisibility('visible');
		await vi.advanceTimersByTimeAsync(700);
		expect(api.markSessionRead).toHaveBeenCalledWith(expect.anything(), 'p-1', B, 3);
	});

	it('tries again at the next event when a call failed, and says nothing', async () => {
		api.listSessionEvents.mockResolvedValueOnce(events(1)).mockResolvedValue(events(4));
		api.markSessionRead.mockRejectedValueOnce(new Error('503'));
		await open();
		await vi.advanceTimersByTimeAsync(700);
		expect(screen.queryByRole('alert')).toBeNull();
		await vi.advanceTimersByTimeAsync(POLL_MS * 3);
		expect(api.markSessionRead.mock.calls.map((c) => c[3])).toEqual([1, 4]);
	});

	it('tries a failed mark again when the tab comes back, though no new event arrived', async () => {
		api.listSessionEvents.mockResolvedValue(events(1, 2));
		api.markSessionRead.mockRejectedValueOnce(new Error('503'));
		await open();
		await vi.advanceTimersByTimeAsync(700);
		expect(api.markSessionRead).toHaveBeenCalledTimes(1);
		setVisibility('hidden');
		setVisibility('visible');
		await vi.advanceTimersByTimeAsync(700);
		expect(api.markSessionRead.mock.calls.map((c) => c[3])).toEqual([2, 2]);
	});

	it('sends nothing until the history has loaded', async () => {
		const rest = new Promise(() => {});
		api.listSessionEvents.mockResolvedValueOnce({ events: [{ seq: 1, kind: 'message' }], next_after_seq: 1, has_more: true }).mockReturnValue(rest);
		vi.useFakeTimers({ shouldAdvanceTime: true });
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
		await vi.advanceTimersByTimeAsync(2500);
		expect(api.markSessionRead).not.toHaveBeenCalled();
	});

	it('marks the session it is shown for, not the one before', async () => {
		api.listSessionEvents.mockResolvedValue(events(5));
		await open(B);
		await vi.advanceTimersByTimeAsync(700);
		await openPopout();
		await fireEvent.click(screen.getByRole('link', { name: /Needs one/ }));
		await vi.advanceTimersByTimeAsync(700);
		expect(api.markSessionRead.mock.calls.map((c) => [c[2], c[3]])).toEqual([[B, 5], [C, 5]]);
	});
});

// IMM-2703: the bar's Edit project link, for a caller who may edit the open session\'s project.
describe('the dashboard bar Edit project link (IMM-2703)', () => {
	const owner = { ...me, roles: [{ role: 'Organization Owner', domain: 'org:o-1' }] } as Me;
	const bar = () => document.querySelector('header.topbar') as HTMLElement;
	const open = async (who: Me) => {
		api.getMe.mockResolvedValue(who);
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
		await screen.findByTestId('bar-title');
	};

	it('shows the link to an editor, to the project edit page, between the title and the tabs', async () => {
		await open(owner);
		const link = await within(bar()).findByRole('link', { name: 'Edit project' });
		expect(link.getAttribute('href')).toBe('/projects?edit=p-1');
		const kids = Array.from(bar().children);
		expect(kids.indexOf(link)).toBe(kids.findIndex((c) => c.matches('[data-testid="bar-title"]')) + 1);
		expect(kids[kids.indexOf(link) + 1].matches('[data-testid="bar-tabs"]')).toBe(true);
		expect(link.getAttribute('title')).toBe('Edit project');
	});

	it('hides the link from a caller who may not edit', async () => {
		await open(me);
		expect(within(bar()).queryByRole('link', { name: 'Edit project' })).toBeNull();
	});

	it('hides the link when the caller edits another project only', async () => {
		await open({ ...me, roles: [{ role: 'Organization Manager', domain: 'p-other' }] } as Me);
		expect(within(bar()).queryByRole('link', { name: 'Edit project' })).toBeNull();
	});

	it('hides the link while the open session\'s project is not in the loaded projects', async () => {
		api.listProjects.mockResolvedValue([]);
		await open(owner);
		expect(within(bar()).queryByRole('link', { name: 'Edit project' })).toBeNull();
	});

	it('on a phone sits in the shell bar after the name, not in the page bar (IMM-3067)', async () => {
		viewport(true);
		await open(owner);
		const phoneBar = screen.getByTestId('phone-bar');
		const link = await within(phoneBar).findByRole('link', { name: 'Edit project' });
		expect(link.getAttribute('href')).toBe('/projects?edit=p-1');
		const title = within(phoneBar).getByTestId('bar-title');
		expect(title.compareDocumentPosition(link) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		// The page draws no bar of its own on a phone (IMM-3104), so the link is not in a second place.
		expect(document.querySelector('header.topbar')).toBeNull();
		expect(screen.getAllByRole('link', { name: 'Edit project' })).toHaveLength(1);
	});

	it('on a phone is not in the shell bar for a caller who may not edit (IMM-3067)', async () => {
		viewport(true);
		await open(me);
		await within(screen.getByTestId('phone-bar')).findByTestId('bar-title');
		expect(screen.queryByRole('link', { name: 'Edit project' })).toBeNull();
	});

	it('is a 44px target', () => {
		const css = readFileSync('src/routes/+page.svelte', 'utf8');
		expect(css).toMatch(/\.bar-edit \{[^}]*min-width: var\(--touch, 44px\);[^}]*min-height: var\(--touch, 44px\);/);
	});
});

// IMM-2551: the dashboard header at each width. happy-dom does no layout, so the structure is pinned as DOM order
// and which elements render, and the media queries are read from the CSS text.
describe('the dashboard header at each width (IMM-2551)', () => {
	const open = async () => {
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
	};
	const bar = () => document.querySelector('header.topbar') as HTMLElement;

	it('on a phone is one row: the Chat and Files tabs and the people control, and no Sessions toggle or avatar (IMM-2600, IMM-3104)', async () => {
		viewport(true);
		await open();
		await screen.findByTestId('bar-title');
		// The shell's bar is the only row: the page draws no bar of its own (IMM-3104).
		expect(document.querySelector('header.topbar')).toBeNull();
		const phoneBar = screen.getByTestId('phone-bar');
		expect(phoneBar.querySelector('button.toggle')).toBeNull();
		const tabs = within(phoneBar).getByRole('navigation', { name: 'Project' });
		const links = within(tabs).getAllByRole('link');
		expect(links.map((a) => a.textContent?.trim())).toEqual(['Chat', 'Files']);
		// Glyphs on a phone (IMM-2667): the label is hidden but stays the name and the tooltip.
		expect(links.map((a) => a.getAttribute('title'))).toEqual(['Chat', 'Files']);
		expect(links.every((a) => a.querySelector('svg') && a.querySelector('span.visually-hidden'))).toBe(true);
		// The Participants tab is the people control (IMM-3104).
		expect(within(phoneBar).getByTestId('people-menu-button')).toBeTruthy();
		expect(within(tabs).queryByRole('link', { name: /Participants/ })).toBeNull();
	});

	it('on a phone puts the title beside the menu button in one bar with the tabs, with no title row or second tab bar or pip in the thread (IMM-3065, IMM-3104)', async () => {
		viewport(true);
		await open();
		const thread = screen.getByRole('region', { name: 'Session' });
		expect(within(thread).queryByRole('navigation', { name: 'Project' })).toBeNull();
		expect(thread.querySelector('.status')).toBeNull();
		expect(within(thread).queryByTestId('session-head')).toBeNull();
		const phoneBar = screen.getByTestId('phone-bar');
		const title = await within(phoneBar).findByTestId('bar-title');
		expect(title.querySelector('h2')?.textContent?.trim()).toBe('Conv 33');
		// One row: the menu button, then the title, then the tabs, all in the same bar (not a bar of its own above the title).
		const button = within(phoneBar).getByTestId('shell-show-left');
		const tabs = within(phoneBar).getByTestId('bar-tabs');
		expect(Array.from(phoneBar.children)[0]).toBe(button);
		expect(button.compareDocumentPosition(title) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(title.compareDocumentPosition(tabs) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(phoneBar.querySelector('[data-testid="phone-title"]')?.contains(title)).toBe(true);
		// The title is not inside the tabs, and the tabs are not inside the title.
		expect(tabs.contains(title)).toBe(false);
		expect(title.contains(tabs)).toBe(false);
		// The tabs are in the same bar, and there is no second tab bar or page bar (IMM-3104).
		expect(document.querySelector('header.topbar')).toBeNull();
		expect(screen.getAllByTestId('bar-tabs')).toHaveLength(1);
		expect(phoneBar.contains(tabs)).toBe(true);
		expect(screen.getAllByRole('navigation', { name: 'Project' })).toHaveLength(1);
	});

	it('on a desktop keeps the title in the page bar, left of the tabs, and draws no phone bar', async () => {
		await open();
		const title = await within(bar()).findByTestId('bar-title');
		expect(screen.queryByTestId('phone-bar')).toBeNull();
		expect(title.compareDocumentPosition(within(bar()).getByTestId('bar-tabs')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it('shows the project name in the bar and the hidden heading when the session has no title, and a titled one unchanged (IMM-2669)', async () => {
		api.getSession.mockImplementation(async (_c: unknown, _p: string, id: string) => detail(id, { title: '' }));
		await open();
		const title = await within(bar()).findByTestId('bar-title');
		await waitFor(() => expect(title.querySelector('h2')?.textContent?.trim()).toBe('Web'));
		expect(within(title).getByRole('button', { name: 'Rename untitled session (Web)' })).toBeTruthy();
		expect(screen.getByTestId('thread-heading').textContent).toBe('Thread: Web');
		// The tab title never used the session title, so it has nothing to fall back from.
		expect(document.title).not.toContain('Web');
	});

	it('keeps a titled session\'s title in the bar and the hidden heading (IMM-2669)', async () => {
		await open();
		const title = await within(bar()).findByTestId('bar-title');
		expect(title.querySelector('h2')?.textContent?.trim()).toBe('Conv 33');
		expect(within(title).getByRole('button', { name: 'Rename session: Conv 33' })).toBeTruthy();
		expect(screen.getByTestId('thread-heading').textContent).toBe('Thread: Conv 33');
	});

	it('on a phone shows no tabs in the bar until a session is open', async () => {
		viewport(true);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('button', { name: 'Open menu' });
		await waitFor(() => expect(document.querySelector('header.topbar')).not.toBeNull());
		expect(within(bar()).queryByRole('navigation', { name: 'Project' })).toBeNull();
		expect(within(bar()).queryByRole('button', { name: 'Sessions' })).toBeNull();
		expect(bar().querySelector('.grow')).not.toBeNull();
	});

	it('on a desktop is the same one row: title, then tabs with their labels, then the avatar (IMM-2668)', async () => {
		viewport(false);
		await open();
		await screen.findByTestId('bar-title');
		const kids = Array.from(bar().children).map((c) => (c.matches('[data-testid="bar-tabs"]') ? 'tabs' : c.matches('[data-testid="bar-title"]') ? 'title' : 'account'));
		expect(kids.slice(0, 2)).toEqual(['title', 'tabs']);
		expect(kids.slice(2).every((k) => k === 'account')).toBe(true);
		const thread = screen.getByRole('region', { name: 'Session' });
		expect(within(thread).queryByRole('navigation', { name: 'Project' })).toBeNull();
		expect(within(thread).queryByTestId('session-head')).toBeNull();
		// Glyph and label both: the label is not visually hidden, only a phone's is.
		const links = within(within(bar()).getByRole('navigation', { name: 'Project' })).getAllByRole('link');
		expect(links.every((a) => a.querySelector('svg') && !a.querySelector(':scope > span:not(.count)')?.classList.contains('visually-hidden'))).toBe(true);
		expect(links.map((a) => a.getAttribute('title'))).toEqual(['Chat', 'Files', 'Participants']);
		expect(within(bar()).getByTestId('bar-title').querySelector('h2')?.textContent?.trim()).toBe('Conv 33');
	});

	// IMM-2667: the left pane is `position: sticky` and 100dvh tall, so reading "is the menu sticky" as "is this the
	// phone" made the stacked-bar offset the viewport's height (it once pushed the pinned tabs that far down the page).
	describe('--menu-bar (IMM-2667)', () => {
		let style: HTMLStyleElement;
		beforeEach(() => {
			vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} unobserve() {} });
			style = document.createElement('style');
			style.textContent = '.phone-bar { position: sticky; }';
			document.head.append(style);
			vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
				return { height: this.matches('.phone-bar') ? 800 : 44 } as DOMRect;
			});
		});
		afterEach(() => {
			style.remove();
			vi.restoreAllMocks();
			vi.unstubAllGlobals();
		});
		const shell = () => screen.getByTestId('main-pane');

		it('is not set on a desktop, where the rail is sticky and as tall as the viewport', async () => {
			viewport(false);
			await open();
			expect(shell().style.getPropertyValue('--menu-bar')).toBe('');
		});

		it('is the measured menu bar height on a phone', async () => {
			viewport(true);
			await open();
			await waitFor(() => expect(shell().style.getPropertyValue('--menu-bar')).toBe('800px'));
		});
	});

	it('pins the bar in the CSS and keeps the title to one line in it', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		expect(page).toMatch(/\.topbar \{[^}]*position: sticky;[^}]*top: var\(--menu-bar, 0px\)/);
		expect(page).not.toContain('--sticky-top');
		expect(page).toMatch(/\.bar-title :global\(h2\) \{[^}]*white-space: nowrap;[^}]*text-overflow: ellipsis/);
	});

	// IMM-2668: .content pads the page (1rem on a phone, 1.5rem 2rem above 640px), so the bar, which is inside it, was
	// inset by that padding on both sides. Measured at 390px: 16px, and 32px at 760px.
	it('spans the whole content column: takes the page padding back as negative margins and hands it to its contents (IMM-2668)', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		const css = readFileSync('src/app.css', 'utf8');
		expect(page).toMatch(/\.topbar \{[^}]*margin: calc\(-1 \* var\(--content-pad-y\)\) calc\(-1 \* var\(--content-pad-x\)\) 1rem;[^}]*padding: 0 var\(--content-pad-x\);/);
		// The same two properties are what .content pads with, at both widths, so the margins cancel it exactly.
		expect(css).toMatch(/\.content \{[^}]*--content-pad-x: 2rem;[^}]*--content-pad-y: 1\.5rem;[^}]*padding: var\(--content-pad-y\) var\(--content-pad-x\);/);
		// One padding declaration, so no later rule can override the variables the bar cancels (a second `padding:` would).
		const content = css.slice(css.indexOf('\n.content {'));
		expect(content.slice(0, content.indexOf('}')).match(/padding\s*:/g)).toHaveLength(1);
		expect(css.match(/\.content\s*\{[^}]*\bpadding\s*:/g)).toHaveLength(1);
		expect(css).toMatch(/max-width: 640px\) \{\s*\.content \{\s*--content-pad-x: 1rem;\s*--content-pad-y: 1rem;/);
	});

	it('is opaque and still 44px: the stream scrolls under it, and an edge shadow rather than a border marks it (IMM-2668)', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		const rule = /\.topbar \{([^}]*)\}/.exec(page)?.[1] ?? '';
		expect(rule).toContain('background: var(--page);');
		expect(rule).toContain('box-shadow: 0 1px 0 var(--divider);');
		expect(rule).not.toMatch(/border/);
	});

	it('lets a desktop tab give up its label before the title is squeezed out (IMM-2668)', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		const wide = page.slice(page.indexOf('@media (min-width: 761px)'));
		expect(wide).toMatch(/\.bar-title \{[^}]*min-width: 6rem;/);
		expect(wide).toMatch(/\.bar-tabs :global\(\.tabs a:not\(\.back\)\) \{[^}]*min-width: 0;/);
		expect(page).toMatch(/\.bar-tabs \{[^}]*flex: 0 1 auto;[^}]*min-width: 0;/);
	});

	it('drops the labels for glyphs in a bar too narrow for them, keeping the name and tooltip (IMM-2668)', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		expect(page).toMatch(/\.topbar \{[^}]*container: topbar \/ inline-size;/);
		const q = page.slice(page.indexOf('@container topbar (max-width: 20rem)'));
		expect(q).toMatch(/\.bar-title \{[^}]*min-width: 0;/);
		expect(q).toMatch(/a:not\(\.back\)\) \{[^}]*min-width: var\(--touch, 44px\);/);
		// Clipped, not display: none, so the label stays the accessible name.
		expect(q).toMatch(/a > span:not\(\.count\)\) \{[^}]*clip-path: inset\(50%\);/);
		expect(q).not.toMatch(/display:\s*none/);
	});

	it('offers the person who started the session the rename, in the bar (IMM-2610, IMM-2668)', async () => {
		viewport(false);
		await open();
		await within(bar()).findByTestId('bar-title');
		expect(within(bar()).getByRole('button', { name: /^Rename session/ })).toBeTruthy();
	});

	it('uses the one width everywhere: 760px for the phone, read from JavaScript by the shell (IMM-2938)', () => {
		expect(NARROW_QUERY).toBe('(max-width: 760px)');
		const css = readFileSync('src/app.css', 'utf8');
		// The shell switches panes in AppShell from narrow.current, so no stylesheet repeats the number.
		expect(css).not.toContain('761px');
		expect(css).not.toContain('max-width: 760px');
		expect(css).not.toContain('1100px');
	});

	it('gives the dashboard one column at every width, the session full width (IMM-2600)', () => {
		const page = readFileSync('src/routes/+page.svelte', 'utf8');
		expect(page).toMatch(/\.dash \{[^}]*grid-template-columns: minmax\(0, 1fr\);/);
		expect(page).not.toMatch(/clamp\(11rem/);
		expect(page).not.toMatch(/minmax\(16rem, 20rem\)/);
		expect(page).not.toMatch(/sessions-panel|\.panel|\.scrim/);
	});
});

// IMM-2779: a session has no Files tab of its own. The bar's Files links the project's page, and an old session
// Files URL redirects there.
describe('Files from the session view (IMM-2779)', () => {
	const open = async (query = '') => {
		fakeRoute.reset(`https://huddle.test/?session=${C}${query}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		return screen.findByRole('region', { name: 'Session' });
	};
	// The redirect leaves the dashboard before its session view can be waited for, so these only start it.
	const start = (query: string) => {
		fakeRoute.reset(`https://huddle.test/?session=${C}${query}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
	};
	const link = (root: HTMLElement, name: string) => within(root).getByRole('link', { name }) as HTMLAnchorElement;
	const bar = () => within(document.querySelector('header.topbar') as HTMLElement).getByRole('navigation', { name: 'Project' });

	it('links Files to the project page, and keeps Chat the session; Files is never current here', async () => {
		await open();
		expect(link(bar(), 'Chat').getAttribute('href')).toBe(`/?session=${C}`);
		expect(link(bar(), 'Files').getAttribute('href')).toBe('/projects/web?tab=files&org=acme');
		expect(link(bar(), 'Chat').getAttribute('aria-current')).toBe('page');
		expect(link(bar(), 'Files').getAttribute('aria-current')).toBeNull();
	});

	it('on a phone, the bar links Files to the same project page', async () => {
		viewport(true);
		await open();
		expect(link(screen.getByTestId('phone-bar'), 'Files').getAttribute('href')).toBe('/projects/web?tab=files&org=acme');
	});

	it('redirects an old session Files URL to the project page, carrying the folder and file across', async () => {
		start('&tab=files&path=docs&file=notes.md');
		await waitFor(() => expect(fakeRoute.href).toBe('https://huddle.test/projects/web?tab=files&path=docs&file=docs%2Fnotes.md&org=acme'));
	});

	it('redirects a bare old Files URL to the project\'s root files, and does not read the folder here', async () => {
		start('&tab=files');
		await waitFor(() => expect(fakeRoute.href).toBe('https://huddle.test/projects/web?tab=files&org=acme'));
		expect(api.listProjectFiles).not.toHaveBeenCalled();
	});

	it('replaces the old URL in history, so Back does not return to it', async () => {
		start('&tab=files&path=docs');
		await waitFor(() => expect(fakeRoute.href).toContain('/projects/web'));
		fakeRoute.back();
		expect(fakeRoute.href).toContain('/projects/web');
	});

	it('does not redirect a session with no tab, or with an unknown or participants tab', async () => {
		for (const q of ['', '&tab=history', '&tab=participants']) {
			cleanup();
			await open(q);
			await new Promise((r) => setTimeout(r, 20));
			expect(fakeRoute.href).toContain('/?session=');
		}
	});
});

// IMM-2607: the Participants tab in the session view.
describe('the Participants tab in the session view (IMM-2607)', () => {
	const open = async (query = '') => {
		fakeRoute.reset(`https://huddle.test/?session=${C}${query}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		return screen.findByRole('region', { name: 'Session' });
	};

	it('adds a Participants tab after Files, linked to tab=participants, with the number of people in the session', async () => {
		const thread = await open();
		const nav = within(document.querySelector('header.topbar') as HTMLElement).getByRole('navigation', { name: 'Project' });
		const tab = within(nav).getByRole('link', { name: /Participants/ }) as HTMLAnchorElement;
		expect(tab.getAttribute('href')).toBe(`/?session=${C}&tab=participants`);
		expect(Array.from(nav.querySelectorAll('a')).map((a) => a.textContent?.replace(/\s+/g, ' ').trim())).toEqual(['Chat', 'Files', expect.stringMatching(/^Participants\s*,\s*2$/)]);
		// Two joined (the owner and Bo), one invited: the invitation is not counted.
		await waitFor(() => expect(within(nav).getByTestId('tab-count-participants').textContent).toContain('2'));
		expect(api.listParticipants).toHaveBeenCalled();
	});

	it('shows the people in place of the stream, and keeps the stream mounted', async () => {
		const thread = await open('&tab=participants');
		expect(await within(thread).findByRole('list', { name: 'People in this session' })).toBeTruthy();
		expect((within(thread).getByTestId('session-chat') as HTMLElement).hidden).toBe(true);
		expect(within(document.querySelector('header.topbar') as HTMLElement).getByRole('link', { name: /Participants/ }).getAttribute('aria-current')).toBe('page');
	});

	it('reads the people again each time the tab is opened', async () => {
		const thread = await open();
		await waitFor(() => expect(api.listParticipants).toHaveBeenCalledTimes(1));
		await fakeRoute.goto(`/?session=${C}&tab=participants`);
		await within(thread).findByRole('list', { name: 'People in this session' });
		await waitFor(() => expect(api.listParticipants).toHaveBeenCalledTimes(2));
	});

	it('on a phone, the bar\'s people control carries the participant count (IMM-2607, IMM-3104)', async () => {
		viewport(true);
		await open('&tab=participants');
		const phoneBar = screen.getByTestId('phone-bar');
		const button = within(phoneBar).getByTestId('people-menu-button');
		expect(button.getAttribute('aria-current')).toBe('page');
		await waitFor(() => expect(button.getAttribute('aria-label')).toMatch(/^Participants: 2 people/));
		// The counts span is "humans · agents"; this fixture has two joined people and no running agents (view is null).
		const counts = within(button).getByTestId('people-counts');
		await waitFor(() => expect(counts.textContent?.replace(/\s+/g, ' ').trim()).toBe('2 · 0'));
		await fireEvent.click(button);
		const manage = await within(phoneBar).findByRole('link', { name: 'Manage people' });
		expect(manage.getAttribute('href')).toBe(`/?session=${C}&tab=participants`);
	});
});

// IMM-2791, IMM-2797: the first line of the session stage is the breadcrumb: the project (and the organization when
// there are several) as links, then the session as the current page.
describe('the dashboard breadcrumb (IMM-2791, IMM-2797)', () => {
	const bar = () => document.querySelector('header.topbar') as HTMLElement;
	const open = async (who: Me) => {
		api.getMe.mockResolvedValue(who);
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await screen.findByRole('region', { name: 'Session' });
		return screen.findByTestId('breadcrumb');
	};

	it('links to the project page as the first line of the session stage, not in the bar', async () => {
		const nav = await open(me);
		const link = within(nav).getByRole('link');
		expect(link.getAttribute('href')).toBe('/projects/web?org=acme');
		expect(bar().contains(nav)).toBe(false);
		expect(nav.closest('section[aria-label="Selected session"]')?.firstElementChild).toBe(nav);
		expect(nav.getAttribute('aria-label')).toBe('Breadcrumb');
		expect(nav.querySelector('[aria-current="page"]')).not.toBeNull();
		expect(nav.textContent).not.toContain('Acme');
	});

	it('names the organization too, as a link to it, when the user is in more than one', async () => {
		const nav = await open({ ...me, multiple_organizations: true } as Me);
		const links = within(nav).getAllByRole('link');
		expect(links).toHaveLength(2);
		expect(links[0].getAttribute('href')).toMatch(/^\/orgs\//);
	});

	it('names the caller\'s own personal organization "Personal", as the switcher does, not by its stored name', async () => {
		api.listOrganizations.mockResolvedValue([
			{ id: 'o-1', slug: 'acme', name: 'Acme Stored Name', personal: true, created_by: me.id },
			{ id: 'o-2', slug: 'bolt', name: 'Bolt' }
		]);
		const nav = await open({ ...me, multiple_organizations: true } as Me);
		await waitFor(() => expect(within(nav).getAllByRole('link')[0].textContent?.trim()).toBe('Personal'));
	});
});

describe('a bare / opens the first session of the list (IMM-2939, IMM-2792)', () => {
	const KEY = 'huddle.lastSession.u-1.o-1';
	const remember = () => localStorage.setItem(KEY, JSON.stringify({ session: B, project: 'p-1' }));
	const stage = () => screen.findByRole('region', { name: 'Selected session' });
	const bare = () => fakeRoute.reset('https://huddle.test/');
	const sessionCalls = () => vi.mocked(goto).mock.calls.filter((c) => String(c[0]).startsWith('/?session='));

	it('remembers the open session per user and organization', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await within(await stage()).findByRole('region', { name: 'Session' });
		await waitFor(() => expect(JSON.parse(localStorage.getItem(KEY)!)).toEqual({ session: B, project: 'p-1' }));
	});

	it('selects the first row of the list, by a replace, and shows it with no inline form', async () => {
		bare();
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await within(await stage()).findByRole('region', { name: 'Session' });
		// The list's first row is the one that needs input, whatever order the API answered in.
		expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`);
		expect(goto).toHaveBeenCalledWith(`/?session=${C}`, expect.objectContaining({ replaceState: true }));
		expect(api.getSession).toHaveBeenCalledWith(expect.anything(), 'p-1', C);
		expect(screen.queryByRole('region', { name: 'New session' })).toBeNull();
		const first = document.querySelector('[data-testid="left-pane"] li[data-id]')!;
		expect(first.getAttribute('data-id')).toBe(C);
		expect(first.querySelector('a')!.getAttribute('aria-current')).toBe('true');
	});

	it('takes the first of the sort the viewer chose, not the first the API returned', async () => {
		bare();
		// Only idle rows, so the tier does not decide: Name puts "Alpha" first, Last update puts "Zed" first.
		api.listActivity.mockResolvedValue([
			row({ id: B, title: 'Zed', status: 'idle', state: 'idle', updated_at: '2026-11-20T10:09:00Z' }),
			row({ id: A, title: 'Alpha', status: 'idle', state: 'idle', updated_at: '2026-11-20T10:01:00Z' })
		]);
		localStorage.setItem('huddle.sessions.sort.u-1', 'name');
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${A}`));
	});

	it('does not reopen the remembered session on a bare /: the first of the list wins', async () => {
		bare();
		remember();
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`));
		expect(api.getSession).not.toHaveBeenCalledWith(expect.anything(), 'p-1', B);
	});

	it('shows only a loading line, and no form, until the list has arrived', async () => {
		bare();
		let release: () => void = () => {};
		const gate = new Promise<void>((r) => (release = r));
		api.listActivity.mockImplementation(async () => (await gate, fourRows()));
		render(Harness);
		const main = await stage();
		expect(within(main).getByRole('status').textContent).toBe('Loading…');
		expect(within(main).queryByRole('region', { name: 'New session' })).toBeNull();
		expect(sessionCalls()).toHaveLength(0);
		release();
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`));
	});

	it('shows a loading line, not the form or the phone hint, while the redirect to the first session lands', async () => {
		bare();
		// The router is held: the redirect is asked for but the URL stays /.
		const real = vi.mocked(goto).getMockImplementation()!;
		vi.mocked(goto).mockImplementation(async () => {});
		try {
			api.listActivity.mockResolvedValue(fourRows());
			render(Harness);
			await waitFor(() => expect(goto).toHaveBeenCalledWith(`/?session=${C}`, expect.objectContaining({ replaceState: true })));
			const main = await stage();
			expect(within(main).getByRole('status').textContent).toBe('Loading…');
			expect(within(main).queryByRole('region', { name: 'New session' })).toBeNull();
			expect(within(main).queryByText('Choose a session from the list.')).toBeNull();
		} finally {
			vi.mocked(goto).mockImplementation(real);
		}
	});

	it('with no session at all, stays on / and the New session form is the empty state', async () => {
		bare();
		api.listActivity.mockResolvedValue([]);
		render(Harness);
		expect(await within(await stage()).findByRole('region', { name: 'New session' })).toBeTruthy();
		expect(fakeRoute.href).toBe('https://huddle.test/');
		expect(sessionCalls()).toHaveLength(0);
		expect(screen.getByText('No active sessions.')).toBeTruthy();
	});

	it('forgets a remembered session that is gone when it is opened directly, as an org switch does (IMM-2861), and goes to /', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		remember();
		api.listActivity.mockResolvedValue([]);
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe('https://huddle.test/'));
		expect(goto).toHaveBeenCalledWith('/', expect.objectContaining({ replaceState: true }));
		expect(localStorage.getItem(KEY)).toBeNull();
	});

	it.each([403, 500])('keeps a remembered session opened directly that fails with a %i: it stays on its page with the error (IMM-2861)', async (status) => {
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		remember();
		api.listActivity.mockImplementation(async (_c: unknown, q: { session_id?: string }) => {
			if (q.session_id) throw new ApiError(status);
			return [];
		});
		render(Harness);
		expect((await screen.findByText(/was not found, or you do not have access/)).getAttribute('role')).toBe('alert');
		await waitFor(() => expect(api.listActivity).toHaveBeenCalledWith(undefined, expect.objectContaining({ session_id: B })));
		expect(goto).not.toHaveBeenCalledWith('/', expect.anything());
		expect(fakeRoute.href).toBe(`https://huddle.test/?session=${B}`);
		expect(localStorage.getItem(KEY)).not.toBeNull();
	});

	it('forgets a remembered session that 404s when opened directly, as after a switch to an org whose last session was deleted (IMM-2861)', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		remember();
		api.listActivity.mockImplementation(async (_c: unknown, q: { session_id?: string }) => {
			if (q.session_id) throw new ApiError(404);
			return [];
		});
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe('https://huddle.test/'));
		expect(localStorage.getItem(KEY)).toBeNull();
	});

	it('still shows the form for ?new=1, whatever is remembered, and does not select anything', async () => {
		remember();
		fakeRoute.reset('https://huddle.test/?new=1');
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		expect(await within(await stage()).findByRole('region', { name: 'New session' })).toBeTruthy();
		await ready();
		expect(fakeRoute.href).toBe('https://huddle.test/?new=1');
		expect(api.getSession).not.toHaveBeenCalled();
		expect(sessionCalls()).toHaveLength(0);
	});

	it('the + button in the sessions pane leads to the form, not back to a session', async () => {
		remember();
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await within(await stage()).findByRole('region', { name: 'Session' });
		// The router is not mounted in a test, so a click does not navigate: follow the link as the router would.
		// A Contributor may run workflows, so + is a menu (IMM-3172) whose first item is the link.
		await fireEvent.click(within(await ready()).getByRole('button', { name: 'New' }));
		const link = screen.getByRole('menuitem', { name: 'New session' });
		expect(link.getAttribute('href')).toBe('/?new=1');
		await fireEvent.click(link);
		expect(newSessionAsk.pending).toBe(true);
		await fakeRoute.goto(link.getAttribute('href')!);
		expect(await within(await stage()).findByRole('region', { name: 'New session' })).toBeTruthy();
		expect(fakeRoute.href).toBe('https://huddle.test/?new=1');
	});

	it('a later bare / (after a session was opened by URL) selects the first again: there is no once-per-load gate', async () => {
		fakeRoute.reset(`https://huddle.test/?session=${A}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await within(await stage()).findByRole('region', { name: 'Session' });
		await fakeRoute.goto('/');
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`));
	});

	it('survives a store that throws', async () => {
		bare();
		const boom = () => {
			throw new Error('blocked');
		};
		vi.stubGlobal('localStorage', { getItem: boom, setItem: boom, removeItem: boom, clear: boom });
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`));
	});
});

describe('the sort and the rows of the sessions pane (IMM-2939, IMM-2873)', () => {
	const order = () => titles();
	beforeEach(() => sessionSort.reset());

	/** The View options menu of the pane's header, opened. */
	const viewMenu = async (pane: HTMLElement) => {
		await fireEvent.click(within(pane).getByRole('button', { name: 'View options' }));
		return screen.findByRole('menu', { name: 'View options' });
	};

	it('restores the sort in the view options: Auto by default, Name and Last update re-order the rows, in the URL and remembered', async () => {
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const pane = await ready();
		let menu = await viewMenu(pane);
		expect(within(menu).getAllByRole('menuitemradio').map((o) => o.textContent?.replace('✓', ''))).toEqual(['Auto', 'Last update', 'Name']);
		expect(within(menu).getByRole('menuitemradio', { name: 'Auto' }).getAttribute('aria-checked')).toBe('true');
		expect(order()).toEqual(['Needs one', 'Working one', 'Unread one', 'Idle one']);
		await fireEvent.click(within(menu).getByRole('menuitemradio', { name: 'Name' }));
		await waitFor(() => expect(order()).toEqual(['Needs one', 'Working one', 'Idle one', 'Unread one']));
		expect(new URL(fakeRoute.href).searchParams.get('sort')).toBe('name');
		await fireEvent.click(within(menu).getByRole('menuitemradio', { name: 'Last update' }));
		await waitFor(() => expect(within(menu).getByRole('menuitemradio', { name: 'Last update' }).getAttribute('aria-checked')).toBe('true'));
		expect(new URL(fakeRoute.href).searchParams.get('sort')).toBe('updated');
		expect(localStorage.getItem('huddle.sessions.sort.u-1')).toBe('updated');
		menu = screen.getByRole('menu', { name: 'View options' });
		expect(within(menu).getByRole('menuitemradio', { name: 'Name' }).getAttribute('aria-checked')).toBe('false');
	});

	it('picks up a remembered sort without the control being touched, and a sort in the URL wins over it', async () => {
		localStorage.setItem('huddle.sessions.sort.u-1', 'name');
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const pane = await ready();
		await waitFor(() => expect(order()).toEqual(['Needs one', 'Working one', 'Idle one', 'Unread one']));
		expect(within(await viewMenu(pane)).getByRole('menuitemradio', { name: 'Name' }).getAttribute('aria-checked')).toBe('true');
		cleanup();
		fakeRoute.reset(`https://huddle.test/?session=${C}&sort=auto`);
		render(Harness);
		await ready();
		await waitFor(() => expect(order()).toEqual(['Needs one', 'Working one', 'Unread one', 'Idle one']));
	});

	it('draws a row as name and time on line one, organization, project and model on line two, as a link to the session', async () => {
		api.listActivity.mockResolvedValue([row({ id: B, title: 'Working one', updated_at: new Date(Date.now() - 2 * 3600_000).toISOString() })]);
		render(Harness);
		await ready();
		const li = document.querySelector('[data-testid="left-pane"] li[data-id]')!;
		expect(li.querySelector('a')!.getAttribute('href')).toBe(`/?session=${B}`);
		for (const sel of ['a', '.name', '[data-testid="row-time"]', '.orgname']) expect(li.querySelector(sel), sel).not.toBeNull();
		expect(li.querySelector('a')!.getAttribute('href')).toBe(`/?session=${B}`);
		expect(li.querySelector('.name')!.textContent).toBe('Working one');
		expect(li.querySelector('[data-testid="row-time"]')!.textContent).toBe('2h');
		expect(li.querySelector('.orgname')!.textContent).toBe('Acme · Web · claude-3-opus');
	});
});

describe('a phone: the list first, a session full screen, Back or Esc to the list (IMM-2939)', () => {
	const pane = () => screen.getByTestId('main-pane');
	const leftPane = () => screen.getByTestId('left-pane');
	const bare = () => fakeRoute.reset('https://huddle.test/');

	it('lands on the list at a bare /: no session opens by itself, the list shows and the session pane is hidden', async () => {
		viewport(true);
		bare();
		localStorage.setItem('huddle.lastSession.u-1.o-1', JSON.stringify({ session: B, project: 'p-1' }));
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await ready();
		await waitFor(() => expect(shell.pane).toBe('left'));
		expect(fakeRoute.href).toBe('https://huddle.test/');
		expect(goto).not.toHaveBeenCalledWith(expect.stringContaining('session='), expect.anything());
		expect(leftPane().hasAttribute('hidden')).toBe(false);
		expect(pane().hasAttribute('hidden')).toBe(true);
		expect(api.getSession).not.toHaveBeenCalled();
		expect(within(pane()).getByText('Choose a session from the list.')).toBeTruthy();
	});

	it('shows the New session form for a phone with no sessions at all', async () => {
		viewport(true);
		bare();
		api.listActivity.mockResolvedValue([]);
		render(Harness);
		// The list is what shows: it says so and has the + button. The form waits in the hidden session pane.
		expect(await within(await ready()).findByText('No active sessions.')).toBeTruthy();
		expect(within(leftPane()).getByRole('button', { name: 'New' })).toBeTruthy();
		await waitFor(() => expect(within(pane()).getByRole('region', { name: 'New session', hidden: true })).toBeTruthy());
		expect(shell.pane).toBe('left');
		expect(fakeRoute.href).toBe('https://huddle.test/');
	});

	it('opens a session full screen on a tap, and the Menu button returns to the list', async () => {
		viewport(true);
		bare();
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const list = await ready();
		await waitFor(() => expect(shell.pane).toBe('left'));
		await fireEvent.click(within(list).getByRole('link', { name: /Working one/ }));
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${B}`));
		await waitFor(() => expect(shell.pane).toBe('main'));
		expect(pane().hasAttribute('hidden')).toBe(false);
		expect(leftPane().hasAttribute('hidden')).toBe(true);
		expect(await within(pane()).findByRole('region', { name: 'Session' })).toBeTruthy();
		await fireEvent.click(screen.getByTestId('shell-show-left'));
		expect(shell.pane).toBe('left');
		expect(leftPane().hasAttribute('hidden')).toBe(false);
	});

	it('Escape in the session returns to the list; Escape in the composer, or another key, does not', async () => {
		viewport(true);
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await within(pane()).findByRole('region', { name: 'Session' });
		expect(shell.pane).toBe('main');
		await fireEvent.keyDown(document.body, { key: 'Enter' });
		expect(shell.pane).toBe('main');
		const box = await screen.findByRole('textbox', { name: 'Follow-up' });
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(shell.pane).toBe('main');
		await fireEvent.keyDown(document.body, { key: 'Escape' });
		expect(shell.pane).toBe('left');
	});

	it('Back from a session to the bare / shows the list again', async () => {
		viewport(true);
		bare();
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		const list = await ready();
		await fireEvent.click(within(list).getByRole('link', { name: /Working one/ }));
		await waitFor(() => expect(shell.pane).toBe('main'));
		fakeRoute.back();
		await waitFor(() => expect(shell.pane).toBe('left'));
		// The shell flips to the main pane on an address change after a microtask: the page's own choice wins.
		await new Promise((r) => setTimeout(r, 20));
		expect(shell.pane).toBe('left');
		expect(fakeRoute.href).toBe('https://huddle.test/');
	});

	it('a wide window opens the first session by itself, and Escape does not hide the session', async () => {
		viewport(false);
		bare();
		api.listActivity.mockResolvedValue(fourRows());
		render(Harness);
		await waitFor(() => expect(fakeRoute.href).toBe(`https://huddle.test/?session=${C}`));
		await within(pane()).findByRole('region', { name: 'Session' });
		await fireEvent.keyDown(document.body, { key: 'Escape' });
		expect(shell.pane).toBe('main');
		expect(pane().hasAttribute('hidden')).toBe(false);
	});
});

describe('New session from a project, and the default project (IMM-2795)', () => {
	const twoProjects = () => api.listProjects.mockResolvedValue([proj(), proj({ id: 'p-2', slug: 'api', name: 'Api' })]);
	const form = async () => within(await within(await screen.findByRole('region', { name: 'Selected session' })).findByRole('region', { name: 'New session' }));
	const picked = async () => ((await form()).getByLabelText('Project') as HTMLSelectElement).value;

	it('opens the form at the project the link names, then drops the parameter and keeps the form', async () => {
		twoProjects();
		localStorage.setItem('huddle.lastSession.u-1.o-1', JSON.stringify({ session: B, project: 'p-1' }));
		fakeRoute.reset('https://huddle.test/?new=1&project=p-2');
		render(Harness);
		await waitFor(async () => expect(await picked()).toBe('p-2'));
		await waitFor(() => expect(fakeRoute.href).toBe('https://huddle.test/?new=1'));
		expect(await picked()).toBe('p-2');
	});

	it('defaults the form to the last session\'s project', async () => {
		twoProjects();
		localStorage.setItem('huddle.lastSession.u-1.o-1', JSON.stringify({ session: B, project: 'p-2' }));
		fakeRoute.reset('https://huddle.test/?new=1');
		render(Harness);
		expect(await picked()).toBe('p-2');
	});

	it('starts at the first project with nothing remembered', async () => {
		twoProjects();
		fakeRoute.reset('https://huddle.test/?new=1');
		render(Harness);
		expect(await picked()).toBe('p-1');
	});
});

describe('the + menu’s Run workflow: the Permission mode choice (IMM-3242)', () => {
	/** Opens + then Run workflow, picks Issue flow, and returns the run form's Permission mode select. */
	async function modeSelect() {
		render(Harness);
		await fireEvent.click(within(await ready()).getByRole('button', { name: 'New' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Run workflow' }));
		await fireEvent.click(await within(await screen.findByRole('list', { name: 'Workflows' })).findByRole('button', { name: 'Issue flow' }));
		return (await screen.findByLabelText('Permission mode')) as HTMLSelectElement;
	}
	const disabled = (s: HTMLSelectElement) => [...s.options].filter((o) => o.disabled).map((o) => o.value);

	beforeEach(async () => {
		const actual = await vi.importActual<typeof import('$lib/api')>('$lib/api');
		vi.mocked(projectAccess).mockImplementation(actual.projectAccess);
		// IMM-3242: Run workflow lists one workflow; IMM-3240: in this block only.
		vi.mocked(workflowRunsRegistry).mockImplementation(
			() => ({ workflows: vi.fn(async () => [{ id: 'w-1', name: 'Issue flow', inputs: [] }]), page: vi.fn(), get: vi.fn() }) as unknown as ReturnType<typeof workflowRunsRegistry>
		);
	});

	afterEach(async () => {
		const actual = await vi.importActual<typeof import('$lib/api/workflowRuns')>('$lib/api/workflowRuns');
		vi.mocked(workflowRunsRegistry).mockImplementation(actual.workflowRunsRegistry);
	});

	it('offers Auto and Auto-accept edits to a Contributor, who holds PermissionRules: Create', async () => {
		// The project default is not read here: that read is the run form's own test.
		const actual = await vi.importActual<typeof import('$lib/api')>('$lib/api');
		vi.mocked(projectAccess).mockImplementation((m) => ({ ...actual.projectAccess(m), canReadPermissionRules: () => false }));
		expect(disabled(await modeSelect())).toEqual([]);
	});

	it('disables Auto and Auto-accept edits without PermissionRules: Create', async () => {
		// No fixed role holds Workflows: Run without Create, so the one right is taken away here.
		const actual = await vi.importActual<typeof import('$lib/api')>('$lib/api');
		vi.mocked(projectAccess).mockImplementation((m) => ({ ...actual.projectAccess(m), canReadPermissionRules: () => false, canCreatePermissionRules: () => false }));
		const select = await modeSelect();
		expect(disabled(select)).toEqual(['accept_edits', 'auto']);
		expect(select.querySelector('option[value="auto"]')?.textContent).toBe('Auto (Needs the right to add always-allow rules)');
	});
});
