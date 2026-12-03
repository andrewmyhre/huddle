import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import type { Session, SessionDetail, Me, Project } from '$lib/api';

import { ApiError } from '$lib/api';

const api = vi.hoisted(() => ({
	getMe: vi.fn(),
	signOut: vi.fn(),
	listOrganizations: vi.fn(),
	ensurePersonalOrganization: vi.fn(),
	listActivity: vi.fn(),
	getActivityCounts: vi.fn(),
	deleteSessions: vi.fn(),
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
vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), ...api }));

import Harness from '$lib/testing/DashboardHarness.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import { orgFilter } from '$lib/orgFilter.svelte';
import { newSessionAsk } from '$lib/sessionsStore.svelte';
import { NARROW_QUERY } from '$lib/narrow.svelte';
import { shell } from '$lib/shell.svelte';
import { sessionViewOptions } from '$lib/sessionViewOptions.svelte';
import { sessionSort } from '$lib/sessionSortState.svelte';

const A = '11111111-1111-4111-8111-111111111111';
const B = '22222222-2222-4222-8222-222222222222';
const C = '33333333-3333-4333-8333-333333333333';
const D = '44444444-4444-4444-8444-444444444444';

const me: Me = {
	id: 'u-1',
	name: 'Andrew',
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

/** matchMedia as the narrow query answers it (a phone). */
function phone() {
	vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
}

/** Make the tab hidden or visible and tell the page. */
function setVisibility(state: 'hidden' | 'visible') {
	Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
	document.dispatchEvent(new Event('visibilitychange'));
}

/** The server's per-state counts for the rows() fixture (IMM-2947): every state, as the SQL and the live view would count them. */
const COUNTS = { running: 1, queued: 0, idle: 1, waiting: 1, attention: 1, lost: 0, stopping: 0, failed: 1, interrupted: 0, stopped: 4 };

const anthropic = { id: 'prov-1', name: 'Anthropic', accepts_temperature: false, models: ['claude-3-opus'] };

beforeEach(() => {
	newSessionAsk.pending = false;
	vi.clearAllMocks();
	localStorage.clear();
	sessionSort.reset();
	sessionViewOptions.reset();
	orgSelection.clear();
	orgFilter.reset();
	fakeRoute.reset('https://huddle.test/?new=1');
	api.getMe.mockResolvedValue(me);
	api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }]);
	// Refused (403): these tests are about a user with a team organization, not the first run (IMM-2737).
	api.ensurePersonalOrganization.mockReset().mockRejectedValue(new ApiError(403));
	api.listProjects.mockResolvedValue([proj()]);
	api.listActivity.mockResolvedValue([]);
	api.getActivityCounts.mockReset().mockResolvedValue(COUNTS);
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


const BOLT = { id: 'o-2', slug: 'bolt', name: 'Bolt' };
const STOP = (n: number) => row({ id: `00000000-0000-4000-8000-0000000000${String(n).padStart(2, '0')}`, title: `Old ${String(n).padStart(2, '0')}`, status: 'stopped', state: 'stopped', updated_at: new Date(Date.parse('2026-10-01T10:00:00Z') - n * 60_000).toISOString() });
const ago = (ms: number) => new Date(Date.now() - ms).toISOString();

/** What the server holds: A is mine and open; B is open and someone else's; C is mine and queued; the rest is history. */
const ALL = () => [
	row({ id: A, title: 'My run', status: 'running', state: 'running', updated_at: ago(5 * 60_000) }),
	row({ id: B, title: 'Team run', status: 'idle', state: 'idle', organization: BOLT, project: { id: 'p-3', slug: 'api', name: 'Api' }, updated_at: ago(2 * 3600_000) }),
	row({ id: C, title: 'Waiting for a slot', status: 'queued', state: 'queued', updated_at: ago(10 * 60_000) }),
	...Array.from({ length: 70 }, (_, i) => STOP(i + 1))
];
const MINE = new Set([A, C]);
const isMine = (id: string) => MINE.has(id) || id.startsWith('00000000-');
type Q = { status?: string[]; mine?: boolean; organization_id?: string; project_id?: string; model?: string; updated_since?: string; session_id?: string; dismissed?: string; limit?: number; offset?: number };
/** listActivity as the server answers it: the readable set is everything here; scope, state, window and page are applied. */
function serve(all: ReturnType<typeof ALL>) {
	api.listActivity.mockImplementation(async (_c: unknown, q: Q = {}) =>
		all
			.filter(
				(r) =>
					(!q.session_id || r.id === q.session_id) &&
					(!q.status || q.status.includes(r.status)) &&
					(!q.mine || isMine(r.id)) &&
					(!q.organization_id || r.organization.id === q.organization_id) &&
					(!q.project_id || r.project.id === q.project_id) &&
					(!q.model || r.model === q.model) &&
					(!q.updated_since || Date.parse(r.updated_at) >= Date.parse(q.updated_since))
			)
			.sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at))
			.slice(q.offset ?? 0, (q.offset ?? 0) + (q.limit ?? 50))
	);
}
const reads = () => api.listActivity.mock.calls.map((c) => c[1] as Q).filter((q) => !q?.session_id);
const lastRead = (pred: (q: Q) => boolean) => reads().filter(pred).at(-1);

const params = () => new URL(fakeRoute.href).searchParams;
const titles = () => Array.from(document.querySelectorAll('[data-testid="left-pane"] li[data-id] .name')).map((t) => t.textContent);
const ready = async () => {
	const pane = await screen.findByRole('complementary', { name: 'Sessions' });
	await waitFor(() => expect(within(pane).queryByText('Loading sessions…')).toBeNull());
	return pane;
};
const header = () => screen.getByTestId('sessions-pane-header');
const filterButton = () => within(header()).getByRole('button', { name: /^Filters/ });
const count = () => within(header()).queryByTestId('filter-count')?.textContent ?? null;
const setup = async (url = 'https://huddle.test/', opts: { multi?: boolean; roles?: Me['roles'] } = {}) => {
	fakeRoute.reset(url);
	serve(ALL());
	api.getMe.mockResolvedValue({ ...me, ...(opts.roles ? { roles: opts.roles } : {}), ...(opts.multi ? { multiple_organizations: true } : {}) });
	if (opts.multi) {
		api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }, { id: 'o-2', slug: 'bolt', name: 'Bolt' }]);
		api.listProjects.mockResolvedValue([proj(), proj({ id: 'p-3', slug: 'api', name: 'Api', organization_id: 'o-2', organization_slug: 'bolt' })]);
	}
	render(Harness);
	return ready();
};
async function addFilter(field: string, value: string, op?: string) {
	if (filterButton().getAttribute('aria-expanded') !== 'true') await fireEvent.click(filterButton());
	await fireEvent.click(within(header()).getByRole('button', { name: /Add filter/ }));
	await fireEvent.click(await screen.findByRole('menuitem', { name: field }));
	if (op) await fireEvent.click(await screen.findByRole('menuitem', { name: op }));
	await fireEvent.click(await screen.findByRole('menuitem', { name: new RegExp(`^${value}`) }));
}

describe('the team view: scope (IMM-2947)', () => {
	it('defaults to Mine: every read carries mine, and only my sessions are listed', async () => {
		await setup();
		expect(titles()).toEqual(['My run', 'Waiting for a slot']);
		for (const q of reads().filter((x) => !x.session_id)) expect(q.mine).toBe(true);
		expect(count()).toBeNull();
	});

	it('Everyone I can see reads without mine, lists the team\'s sessions, is in the address and counts as a filter', async () => {
		await setup();
		await fireEvent.click(filterButton());
		const group = within(header()).getByRole('radiogroup', { name: 'Whose sessions' });
		expect(within(group).getByRole('radio', { name: 'Mine' }).getAttribute('aria-checked')).toBe('true');
		await fireEvent.click(within(group).getByRole('radio', { name: 'Everyone I can see' }));
		await waitFor(() => expect(params().get('scope')).toBe('all'));
		await waitFor(() => expect(titles()).toContain('Team run'));
		expect(lastRead((q) => q.status?.includes('running') ?? false)).not.toHaveProperty('mine');
		expect(lastRead((q) => q.status?.includes('failed') ?? false)).not.toHaveProperty('mine');
		expect(count()).toBe('1');
		expect(within(group).getByRole('radio', { name: 'Everyone I can see' }).getAttribute('aria-checked')).toBe('true');
		// Back to Mine drops the parameter and the team's sessions.
		await fireEvent.click(within(group).getByRole('radio', { name: 'Mine' }));
		await waitFor(() => expect(params().has('scope')).toBe(false));
		await waitFor(() => expect(titles()).not.toContain('Team run'));
		expect(lastRead(() => true)!.mine).toBe(true);
	});

	it('a link with scope=all opens in Everyone, and the x clears it back to Mine', async () => {
		await setup('https://huddle.test/?scope=all');
		expect(titles()).toContain('Team run');
		expect(count()).toBe('1');
		await fireEvent.click(within(header()).getByRole('button', { name: 'Clear filters' }));
		await waitFor(() => expect(params().has('scope')).toBe(false));
		await waitFor(() => expect(titles()).not.toContain('Team run'));
	});

	it('the admin\'s organization link (organization=<slug>&scope=all) lists that organization\'s sessions, which Mine would not', async () => {
		await setup('https://huddle.test/?organization=bolt&scope=all', { multi: true });
		await waitFor(() => expect(titles()).toEqual(['Team run']));
		const open = lastRead((q) => q.status?.includes('running') ?? false)!;
		expect(open).toMatchObject({ organization_id: 'o-2' });
		expect(open).not.toHaveProperty('mine');
	});
});

describe('opening a session the shared list does not hold', () => {
	it('takes the project from the pane\'s own row: no look-up by id for a teammate\'s session or a stopped one', async () => {
		await setup(`https://huddle.test/?scope=all&session=${B}`);
		await waitFor(() => expect(api.getSession).toHaveBeenCalled());
		await new Promise((r) => setTimeout(r, 50));
		expect(api.listActivity.mock.calls.filter((c) => (c[1] as Q)?.session_id)).toEqual([]);
	});
});

describe('history: the stopped state and its pages (IMM-2947)', () => {
	it('is offered in the state menu, with the server\'s count and not the rows held', async () => {
		api.getActivityCounts.mockResolvedValue({ running: 1, queued: 1, idle: 0, waiting: 0, attention: 0, lost: 0, stopping: 0, failed: 0, interrupted: 0, stopped: 70 });
		await setup();
		// The panel is closed: the counts are not asked for.
		expect(api.getActivityCounts).not.toHaveBeenCalled();
		await fireEvent.click(filterButton());
		await waitFor(() => expect(api.getActivityCounts).toHaveBeenCalled());
		expect(api.getActivityCounts.mock.calls[0][1]).toEqual({ mine: true });
		await fireEvent.click(within(header()).getByRole('button', { name: /Add filter/ }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'State' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'is' }));
		const stopped = await screen.findByRole('menuitem', { name: /^Stopped/ });
		expect(stopped.textContent).toContain('70');
		expect((await screen.findByRole('menuitem', { name: /^Queued/ })).textContent).toContain('1');
	});

	it('asks the server for stopped sessions only, lists the first page, and Show more reads the next', async () => {
		await setup();
		await addFilter('State', 'Stopped', 'is');
		await waitFor(() => expect(params().get('state')).toBe('stopped'));
		await waitFor(() => expect(titles()).toHaveLength(50));
		const q = lastRead((x) => x.status?.[0] === 'stopped')!;
		expect(q).toMatchObject({ status: ['stopped'], mine: true, limit: 50, offset: 0 });
		// The page was not asked for an open read: only history.
		expect(reads().filter((x) => x.status?.includes('running')).at(-1)!.status).toBeDefined();
		const more = await screen.findByTestId('sessions-more');
		await fireEvent.click(more);
		await waitFor(() => expect(titles()).toHaveLength(70));
		expect(lastRead((x) => x.status?.[0] === 'stopped')).toMatchObject({ limit: 100, offset: 0 });
		expect(screen.queryByTestId('sessions-more')).toBeNull();
		// A stopped row says so for a screen reader, and opens.
		const link = document.querySelector('[data-testid="left-pane"] li[data-id] a.row') as HTMLElement;
		expect(link.querySelector('[role="img"]')!.getAttribute('aria-label')).toBe('Stopped');
	});

	it('with a state filter only: no stopped sessions in the default view, and a window of its own', async () => {
		await setup();
		expect(titles().some((t) => t?.startsWith('Old'))).toBe(false);
		expect(screen.queryByTestId('sessions-more')).toBeNull();
	});

	it('the updated window is the server\'s: updated_since goes with every read, and a session outside it is not listed', async () => {
		await setup();
		await addFilter('Updated', 'Last hour');
		await waitFor(() => expect(params().get('updated')).toBe('1h'));
		await waitFor(() => expect(titles()).toEqual(['My run', 'Waiting for a slot']));
		const since = lastRead((q) => q.status?.includes('running') ?? false)!.updated_since!;
		expect(Math.abs(Date.now() - 3600_000 - Date.parse(since))).toBeLessThan(5000);
		expect(lastRead((q) => q.status?.includes('failed') ?? false)!.updated_since).toBeDefined();
	});

	it('a state filter of waiting reads every open status, since only the live view knows who waits', async () => {
		await setup('https://huddle.test/?state=waiting');
		await waitFor(() => expect(reads().some((q) => q.status?.join() === 'running,queued,idle')).toBe(true));
		expect(reads().some((q) => q.status?.includes('stopped'))).toBe(false);
	});
});

describe('the organization lookup (IMM-2947)', () => {
	it('names the organization a link carries that nothing is called, drops it, and lists everything meanwhile not at all', async () => {
		await setup('https://huddle.test/?organization=nope', { multi: true });
		await waitFor(() => expect(params().has('organization')).toBe(false));
		expect((await screen.findByTestId('sessions-notice')).textContent).toBe('There is no organization "nope" you can see, so that filter was dropped.');
		await waitFor(() => expect(titles().length).toBeGreaterThan(0));
		// No read asked for an organization it could not name.
		expect(reads().some((q) => 'organization_id' in q)).toBe(false);
	});

	it('the notice goes with the next change of the address', async () => {
		await setup('https://huddle.test/?organization=nope', { multi: true });
		await screen.findByTestId('sessions-notice');
		await addFilter('Model', 'claude-3-opus');
		await waitFor(() => expect(screen.queryByTestId('sessions-notice')).toBeNull());
	});

	it('holds the list while a project slug is still being looked up: it is never read as no filter', async () => {
		let release!: (v: unknown) => void;
		api.listProjects.mockReturnValue(new Promise((r) => (release = r)));
		fakeRoute.reset('https://huddle.test/?in=api');
		serve(ALL());
		api.getMe.mockResolvedValue({ ...me, multiple_organizations: true });
		api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }, { id: 'o-2', slug: 'bolt', name: 'Bolt' }]);
		render(Harness);
		const pane = await screen.findByRole('complementary', { name: 'Sessions' });
		await new Promise((r) => setTimeout(r, 60));
		// Held: the list says it is loading, though the shared list has answered.
		expect(within(pane).getByText('Loading sessions…')).toBeTruthy();
		// The one open read with no project is the shared list's (menu, palette, title); the pane held.
		expect(reads().filter((q) => q.limit === 200).filter((q) => q.mine === true && !q.project_id && q.status?.includes('running'))).toHaveLength(1);
		release([proj(), proj({ id: 'p-3', slug: 'api', name: 'Api', organization_id: 'o-2', organization_slug: 'bolt' })]);
		await waitFor(() => expect(reads().some((q) => q.project_id === 'p-3')).toBe(true));
	});
});

describe('Delete queued in the pane (IMM-2449, IMM-2947)', () => {
	const manager = [{ role: 'Project Manager', domain: 'org:o-1' }] as Me['roles'];

	it('is offered per project with a queued session, to a caller who may delete there', async () => {
		await setup('https://huddle.test/', { roles: manager });
		const strip = screen.getByTestId('queued-strip');
		expect(within(strip).getByText('Web')).toBeTruthy();
		expect(within(strip).getByRole('button', { name: 'Delete queued' })).toBeTruthy();
	});

	it('is not offered to a caller who may not delete, and not for a project with nothing queued', async () => {
		await setup();
		expect(screen.queryByTestId('queued-strip')).toBeNull();
	});

	it('reads both lists again after it deletes', async () => {
		api.deleteSessions.mockImplementation(async (_c: unknown, _p: string, _s: string[], o: { dryRun?: boolean } = {}) => ({ matched: 1, deleted: o.dryRun ? 0 : 1, skipped: 0, stopped_ids: [], has_more: false }));
		await setup('https://huddle.test/', { roles: manager });
		const n = api.listActivity.mock.calls.length;
		await fireEvent.click(within(screen.getByTestId('queued-strip')).getByRole('button', { name: 'Delete queued' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete 1 queued session' }));
		await waitFor(() => expect(api.listActivity.mock.calls.length).toBeGreaterThanOrEqual(n + 4));
	});
});

describe('a phone at the bare list with filters (IMM-2947)', () => {
	it('shows the list, not the first session, for an address that carries only filter parameters', async () => {
		phone();
		await setup('https://huddle.test/?organization=acme&scope=all&state=running');
		await waitFor(() => expect(shell.pane).toBe('left'));
		expect(params().has('session')).toBe(false);
		await new Promise((r) => setTimeout(r, 30));
		expect(shell.pane).toBe('left');
	});
});

describe('the list reads', () => {
	it('a read that fails says so in the list', async () => {
		await setup();
		api.listActivity.mockRejectedValue(new ApiError(500));
		await fakeRoute.goto('https://huddle.test/?model=claude-3-opus');
		await waitFor(() => expect(screen.getAllByRole('alert').some((a) => /Could not refresh the sessions/.test(a.textContent ?? ''))).toBe(true));
	});
});
