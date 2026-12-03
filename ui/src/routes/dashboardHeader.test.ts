import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import { inv } from '$lib/testing/invitationFixtures';
import type { Session, SessionDetail, Me, Project } from '$lib/api';

import { ApiError } from '$lib/api';

const api = vi.hoisted(() => ({
	getMe: vi.fn(),
	signOut: vi.fn(),
	listOrganizations: vi.fn(),
	ensurePersonalOrganization: vi.fn(),
	listActivity: vi.fn(),
	getActivityCounts: vi.fn(),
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


const BOLT = { id: 'o-2', slug: 'bolt', name: 'Bolt' };
const rows = () => [
	row({ id: A, title: 'Fix login', status: 'running', state: 'running', model: 'claude-3-opus', updated_at: new Date(Date.now() - 5 * 60_000).toISOString() }),
	row({ id: B, title: 'Write docs', status: 'idle', state: 'idle', model: 'claude-4', updated_at: new Date(Date.now() - 3 * 3600_000).toISOString(), project: { id: 'p-2', slug: 'site', name: 'Site' } }),
	row({ id: C, title: 'Needs answer', state: 'waiting', waiting: true, organization: BOLT, project: { id: 'p-3', slug: 'api', name: 'Api' }, model: 'claude-4', updated_at: new Date(Date.now() - 2 * 86_400_000).toISOString() }),
	row({ id: D, title: 'Broke', status: 'failed', state: 'failed', organization: BOLT, project: { id: 'p-3', slug: 'api', name: 'Api' }, model: 'claude-3-opus', updated_at: new Date(Date.now() - 20 * 60_000).toISOString() })
];
const multiOrgMe = { ...me, multiple_organizations: true, roles: [{ role: 'Contributor', domain: 'org:o-1' }, { role: 'Contributor', domain: 'org:o-2' }] } as Me;

const sorted = (l: (string | null)[]) => [...l].sort();
const params = () => new URL(fakeRoute.href).searchParams;
/**
 * listActivity as the server answers it (IMM-2947): the pane's own list reads with the scope, state and updated filters,
 * so the fake applies the terms a read can carry, as the SQL does: status, organization, project, model, updated since.
 */
export function serve(all: ReturnType<typeof rows>) {
	api.listActivity.mockImplementation(
		async (_c: unknown, q: { status?: string[]; organization_id?: string; project_id?: string; model?: string; updated_since?: string; session_id?: string; limit?: number; offset?: number }) =>
			all
				.filter(
					(r) =>
						(!q.session_id || r.id === q.session_id) &&
						(!q.status || q.status.includes(r.status)) &&
						(!q.organization_id || r.organization.id === q.organization_id) &&
						(!q.project_id || r.project.id === q.project_id) &&
						(!q.model || r.model === q.model) &&
						(!q.updated_since || Date.parse(r.updated_at) >= Date.parse(q.updated_since))
				)
				.slice(q.offset ?? 0, (q.offset ?? 0) + (q.limit ?? 50))
	);
}
const setup = async (url = 'https://huddle.test/', opts: { multi?: boolean } = {}) => {
	fakeRoute.reset(url);
	serve(rows());
	if (opts.multi) {
		api.getMe.mockResolvedValue(multiOrgMe);
		api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }, { id: 'o-2', slug: 'bolt', name: 'Bolt' }]);
		api.listProjects.mockResolvedValue([proj(), proj({ id: 'p-2', slug: 'site', name: 'Site' }), proj({ id: 'p-3', slug: 'api', name: 'Api', organization_id: 'o-2', organization_slug: 'bolt' })]);
	}
	render(Harness);
	return ready();
};
const header = () => screen.getByTestId('sessions-pane-header');
const search = () => within(header()).getByRole('searchbox') as HTMLInputElement;
const filterButton = () => within(header()).getByRole('button', { name: /^Filters/ });
const count = () => within(header()).queryByTestId('filter-count')?.textContent ?? null;
/** Open the filter panel and add `field is value` (a state also asks for the operator). */
async function addFilter(field: string, value: string, op?: string) {
	if (filterButton().getAttribute('aria-expanded') !== 'true') await fireEvent.click(filterButton());
	await fireEvent.click(within(header()).getByRole('button', { name: /Add filter/ }));
	await fireEvent.click(await screen.findByRole('menuitem', { name: field }));
	if (op) await fireEvent.click(await screen.findByRole('menuitem', { name: op }));
	await fireEvent.click(await screen.findByRole('menuitem', { name: new RegExp(`^${value}`) }));
}
const viewMenu = async () => {
	await fireEvent.click(within(header()).getByRole('button', { name: 'View options' }));
	return screen.findByRole('menu', { name: 'View options' });
};

describe('search (IMM-2943)', () => {
	it('filters the list by name as you type, and by details, and a cleared box brings the rest back', async () => {
		await setup();
		expect(sorted(titles())).toEqual(['Broke', 'Fix login', 'Needs answer', 'Write docs']);
		await fireEvent.input(search(), { target: { value: 'doc' } });
		await waitFor(() => expect(titles()).toEqual(['Write docs']));
		await fireEvent.input(search(), { target: { value: 'bolt' } });
		await waitFor(() => expect(sorted(titles())).toEqual(['Broke', 'Needs answer']));
		await fireEvent.input(search(), { target: { value: 'claude-4 site' } });
		await waitFor(() => expect(titles()).toEqual(['Write docs']));
		await fireEvent.input(search(), { target: { value: '' } });
		await waitFor(() => expect(titles()).toHaveLength(4));
		expect(params().has('q')).toBe(false);
	});

	it('is in the URL, replacing the history entry rather than adding one per letter, and says so when nothing matches', async () => {
		await setup(`https://huddle.test/?session=${A}`);
		await addFilter('Model', 'claude-4');
		await waitFor(() => expect(params().get('model')).toBe('claude-4'));
		await fireEvent.input(search(), { target: { value: 'z' } });
		await fireEvent.input(search(), { target: { value: 'zz' } });
		await waitFor(() => expect(params().get('q')).toBe('zz'));
		expect(await screen.findByText('No sessions match the search and filters.')).toBeTruthy();
		// One Back undoes the filter, not a letter: the typing replaced its entry, it did not add one per letter.
		fakeRoute.back();
		expect(params().has('q')).toBe(false);
		expect(params().has('model')).toBe(false);
	});

	it('follows the URL: a link with q fills the box and filters, and Back empties it', async () => {
		await setup('https://huddle.test/?q=login');
		expect(search().value).toBe('login');
		expect(titles()).toEqual(['Fix login']);
		await fireEvent.input(search(), { target: { value: 'login zq' } });
		await waitFor(() => expect(titles()).toEqual([]));
		fakeRoute.reset('https://huddle.test/?q=docs');
		await waitFor(() => expect(search().value).toBe('docs'));
		await waitFor(() => expect(titles()).toEqual(['Write docs']));
	});
});

describe('the filter button and panel (IMM-2943)', () => {
	it('shows a glyph and no count with no filters; the panel is hidden, opens on the glyph and hides on a second click', async () => {
		await setup();
		expect(count()).toBeNull();
		expect(within(header()).queryByRole('button', { name: 'Clear filters' })).toBeNull();
		expect(filterButton().getAttribute('aria-expanded')).toBe('false');
		expect(within(header()).queryByRole('group', { name: 'Filters' })).toBeNull();
		await fireEvent.click(filterButton());
		expect(filterButton().getAttribute('aria-expanded')).toBe('true');
		expect(within(header()).getByRole('group', { name: 'Filters' })).toBeTruthy();
		expect(within(header()).getByRole('button', { name: /Add filter/ })).toBeTruthy();
		await fireEvent.click(filterButton());
		expect(within(header()).queryByRole('group', { name: 'Filters' })).toBeNull();
	});

	it('counts each filter added, and the x clears them all, keeping the search', async () => {
		await setup();
		await fireEvent.input(search(), { target: { value: 'o' } });
		await addFilter('Model', 'claude-4');
		await waitFor(() => expect(count()).toBe('1'));
		expect(filterButton().getAttribute('aria-label')).toBe('Filters, 1 active');
		await addFilter('Updated', 'Last 24 hours');
		await waitFor(() => expect(count()).toBe('2'));
		await waitFor(() => expect(titles()).toEqual(['Write docs']));
		await fireEvent.click(within(header()).getByRole('button', { name: 'Clear filters' }));
		await waitFor(() => expect(count()).toBeNull());
		expect(params().has('model')).toBe(false);
		expect(params().has('updated')).toBe(false);
		expect(params().get('q')).toBe('o');
		expect(within(header()).queryByRole('group', { name: 'Filters' })).toBeNull();
		await waitFor(() => expect(titles().length).toBeGreaterThan(1));
	});

	it('a chip in the panel removes its own filter and lowers the count', async () => {
		await setup('https://huddle.test/?model=claude-4&updated=24h');
		expect(count()).toBe('2');
		await fireEvent.click(filterButton());
		await fireEvent.click(within(header()).getByRole('button', { name: 'Remove filter: Model is claude-4' }));
		await waitFor(() => expect(count()).toBe('1'));
		expect(params().has('model')).toBe(false);
		expect(params().get('updated')).toBe('24h');
	});

	it('filters by model', async () => {
		await setup();
		await addFilter('Model', 'claude-4');
		await waitFor(() => expect(sorted(titles())).toEqual(['Needs answer', 'Write docs']));
		expect(params().get('model')).toBe('claude-4');
	});

	it('filters by updated', async () => {
		await setup();
		await addFilter('Updated', 'Last hour');
		await waitFor(() => expect(sorted(titles())).toEqual(['Broke', 'Fix login']));
		expect(params().get('updated')).toBe('1h');
	});

	it('filters by project, naming it with its organization on an instance with several', async () => {
		await setup('https://huddle.test/', { multi: true });
		await addFilter('Project', 'Bolt / Api');
		await waitFor(() => expect(sorted(titles())).toEqual(['Broke', 'Needs answer']));
		expect(params().get('in')).toBe('p-3');
	});

	it('filters by organization, and choosing another organization clears a project of the first', async () => {
		await setup('https://huddle.test/?in=p-2', { multi: true });
		expect(titles()).toEqual(['Write docs']);
		await addFilter('Organization', 'Bolt');
		await waitFor(() => expect(params().get('organization')).toBe('o-2'));
		expect(params().has('in')).toBe(false);
		await waitFor(() => expect(sorted(titles())).toEqual(['Broke', 'Needs answer']));
	});

	it('offers no organization filter where there is one organization', async () => {
		await setup();
		await fireEvent.click(filterButton());
		await fireEvent.click(within(header()).getByRole('button', { name: /Add filter/ }));
		const fields = (await screen.findAllByRole('menuitem')).map((m) => m.textContent);
		expect(fields).toEqual(['State', 'Project', 'Model', 'Updated']);
	});

	it('filters by state, with the number of sessions in each state, and failed sessions are filtered like any other', async () => {
		await setup();
		await fireEvent.click(filterButton());
		await fireEvent.click(within(header()).getByRole('button', { name: /Add filter/ }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'State' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'is' }));
		const failed = await screen.findByRole('menuitem', { name: /^Failed/ });
		expect(failed.textContent).toContain('1');
		// Stopped history is offered now (IMM-2947), with the server's count, not the rows held.
		expect((await screen.findByRole('menuitem', { name: /^Stopped/ })).textContent).toContain('4');
		await fireEvent.click(failed);
		await waitFor(() => expect(titles()).toEqual(['Broke']));
		expect(params().get('state')).toBe('failed');
		expect(count()).toBe('1');
		// "is not": every state but this one.
		await addFilter('State', 'Failed', 'is not');
		await waitFor(() => expect(count()).toBeTruthy());
	});

	it('applies the filters of the URL on load, and a filtered-out session that is open stays open', async () => {
		await setup(`https://huddle.test/?session=${C}&organization=acme&state=running`);
		expect(titles()).toEqual(['Fix login']);
		expect(count()).toBe('2');
		expect(params().get('session')).toBe(C);
	});

	it('a bare / opens the first session that the filters let through', async () => {
		await setup('https://huddle.test/?q=docs');
		await waitFor(() => expect(params().get('session')).toBe(B));
		expect(params().get('q')).toBe('docs');
	});
});

describe('an organization link from the admin page (IMM-2943)', () => {
	it('lands on the list filtered to that organization, by its slug, shown as its name in the panel', async () => {
		await setup('https://huddle.test/?organization=bolt', { multi: true });
		expect(sorted(titles())).toEqual(['Broke', 'Needs answer']);
		expect(count()).toBe('1');
		await fireEvent.click(filterButton());
		expect(within(header()).getByRole('button', { name: 'Edit filter: Organization is Bolt' })).toBeTruthy();
		// Auto-selection opens the first row of the filtered list, with the filter kept.
		await waitFor(() => expect(params().get('session')).toBe(C));
		expect(params().get('organization')).toBe('bolt');
	});

	it('keeps the slug the link carried while its filter stands, and clearing it shows every session', async () => {
		await setup('https://huddle.test/?organization=bolt', { multi: true });
		await addFilter('Model', 'claude-3-opus');
		await waitFor(() => expect(titles()).toEqual(['Broke']));
		expect(params().get('organization')).toBe('bolt');
		await fireEvent.click(within(header()).getByRole('button', { name: 'Clear filters' }));
		await waitFor(() => expect(titles()).toHaveLength(4));
	});
});

describe('the row fields (view options, IMM-2943)', () => {
	const line2 = (id: string) => document.querySelector(`[data-testid="left-pane"] li[data-id="${id}"] [data-testid="row-details"]`)?.textContent ?? null;

	it('show organization, project and model on line 2 and each can be turned off, remembered for the user', async () => {
		await setup();
		expect(line2(A)).toBe('Acme · Web · claude-3-opus');
		const menu = await viewMenu();
		expect(within(menu).getAllByRole('menuitemcheckbox').map((m) => m.getAttribute('aria-checked'))).toEqual(['true', 'true', 'true', 'true', 'false']);
		await fireEvent.click(within(menu).getByRole('menuitemcheckbox', { name: 'Project' }));
		await waitFor(() => expect(line2(A)).toBe('Acme · claude-3-opus'));
		expect(localStorage.getItem('huddle.sessions.fields.u-1')).toBe('["organization","model","branch"]');
		await fireEvent.click(within(menu).getByRole('menuitemcheckbox', { name: 'Organization' }));
		await waitFor(() => expect(line2(A)).toBe('claude-3-opus'));
		await fireEvent.click(within(menu).getByRole('menuitemcheckbox', { name: 'Model' }));
		await waitFor(() => expect(line2(A)).toBeNull());
		expect(titles()).toHaveLength(4);
		await fireEvent.click(within(menu).getByRole('menuitemcheckbox', { name: 'Model' }));
		await waitFor(() => expect(line2(A)).toBe('claude-3-opus'));
		expect(within(menu).getByRole('menuitemcheckbox', { name: 'Project' }).getAttribute('aria-checked')).toBe('false');
	});

	it('apply from the stored choice when the page opens', async () => {
		localStorage.setItem('huddle.sessions.fields.u-1', '["project"]');
		await setup();
		await waitFor(() => expect(line2(A)).toBe('Web'));
	});
});

describe('select items and the bulk action (IMM-2943)', () => {
	const boxes = () => Array.from(document.querySelectorAll<HTMLInputElement>('[data-testid="left-pane"] li[data-id] input[type="checkbox"]'));
	const startSelecting = async () => {
		await fireEvent.click(within(await viewMenu()).getByRole('menuitemcheckbox', { name: 'Select items' }));
	};

	it('shows checkboxes only after Select items, and a click on a row ticks it instead of opening it', async () => {
		await setup(`https://huddle.test/?session=${A}`);
		expect(boxes()).toHaveLength(0);
		expect(screen.queryByTestId('selected-count')).toBeNull();
		await startSelecting();
		expect(boxes()).toHaveLength(4);
		expect(screen.getByTestId('selected-count').textContent).toBe('None selected');
		await fireEvent.click(screen.getByRole('link', { name: /Write docs/ }));
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('1 selected'));
		expect(params().get('session')).toBe(A);
		expect(boxes().filter((b) => b.checked)).toHaveLength(1);
		await fireEvent.click(screen.getByRole('link', { name: /Write docs/ }));
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('None selected'));
	});

	it('select all ticks every shown session, only the ones the filters let through, and Done leaves select mode', async () => {
		await setup(`https://huddle.test/?session=${A}&updated=24h`);
		await startSelecting();
		// Three sessions are shown; one is in an organization the caller cannot act in, so it has no checkbox to tick.
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select all 2 shown sessions' }));
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('2 selected'));
		// A filter that hides a picked row drops it from the selection.
		await addFilter('Model', 'claude-4');
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('1 selected'));
		expect(boxes().filter((b) => b.checked).map((b) => b.getAttribute('aria-label'))).toEqual(['Select Write docs']);
		// The dropped pick stays dropped when the filter is lifted: it does not come back ticked.
		await fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }));
		await waitFor(() => expect(boxes()).toHaveLength(4));
		expect(boxes().filter((b) => b.checked).map((b) => b.getAttribute('aria-label'))).toEqual(['Select Write docs']);
		expect(screen.getByTestId('selected-count').textContent).toBe('1 selected');
		await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
		expect(boxes()).toHaveLength(0);
		expect(screen.queryByTestId('selected-count')).toBeNull();
	});

	it('Stop runs on each selected session through its own project, after a confirmation naming the count, then the picked rows leave the selection and the list is read again', async () => {
		await setup(`https://huddle.test/?session=${A}`);
		await startSelecting();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select Fix login' }));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select Write docs' }));
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('2 selected'));
		const reads = api.listActivity.mock.calls.length;
		await fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'Stop' }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Stop 2 sessions?' });
		expect(api.stopSession).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Stop 2 sessions' }));
		await waitFor(() => expect(api.stopSession).toHaveBeenCalledTimes(2));
		expect(api.stopSession.mock.calls.map((c) => [c[1], c[2]]).sort()).toEqual([['p-1', A], ['p-2', B]].sort());
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('None selected'));
		await waitFor(() => expect(api.listActivity.mock.calls.length).toBeGreaterThan(reads));
		expect(await screen.findByText('Stopped 2.')).toBeTruthy();
	});

	it('a cancelled confirmation stops nothing and keeps the selection', async () => {
		await setup(`https://huddle.test/?session=${A}`);
		await startSelecting();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select Fix login' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'Stop' }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Cancel' }));
		expect(api.stopSession).not.toHaveBeenCalled();
		expect(screen.getByTestId('selected-count').textContent).toBe('1 selected');
	});

	it('leaves a session the caller cannot act on unticked, with the reason, and Actions off with none chosen', async () => {
		api.getMe.mockResolvedValue({ ...me, roles: [{ role: 'Viewer', domain: 'org:o-1' }] });
		await setup(`https://huddle.test/?session=${A}`);
		await startSelecting();
		expect(boxes().every((b) => b.disabled)).toBe(true);
		expect(document.querySelector('[data-testid="left-pane"] li[data-id] label.pick')!.getAttribute('title')).toBe('You do not have permission to act on sessions in this project.');
		await fireEvent.click(screen.getByRole('link', { name: /Write docs/ }));
		expect(screen.getByTestId('selected-count').textContent).toBe('None selected');
		expect((screen.getByRole('button', { name: 'Actions' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('on a phone, tapping a row in select mode ticks it and leaves the list showing', async () => {
		phone();
		await setup('https://huddle.test/');
		await waitFor(() => expect(shell.pane).toBe('left'));
		await startSelecting();
		await fireEvent.click(screen.getByRole('link', { name: /Write docs/ }));
		await waitFor(() => expect(screen.getByTestId('selected-count').textContent).toBe('1 selected'));
		expect(boxes().filter((b) => b.checked)).toHaveLength(1);
		expect(shell.pane).toBe('left');
		// Out of select mode a tap opens the session, as before.
		await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
		await fireEvent.click(screen.getByRole('link', { name: /Write docs/ }));
		await waitFor(() => expect(shell.pane).toBe('main'));
	});
});
