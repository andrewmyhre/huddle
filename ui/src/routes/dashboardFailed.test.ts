import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { goto } from '$app/navigation';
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
	listProjects: vi.fn(),
	getSession: vi.fn(),
	listSessionEvents: vi.fn(),
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	listProjectImages: vi.fn(),
	createSession: vi.fn(),
	stopSession: vi.fn(),
	markSessionRead: vi.fn(),
	getMySettings: vi.fn(),
	listUsers: vi.fn(),
	listProjectFiles: vi.fn(),
	// Called by the open session's panels; unmocked they made real fetches to localhost:3000 (IMM-2704).
	listParticipants: vi.fn(),
	listSessionInvitations: vi.fn(),
	listRequests: vi.fn(),
	dismissSession: vi.fn(),
	resumeSession: vi.fn()
}));
vi.mock('$app/state', async () => ({ page: (await import('$lib/testing/fakePage.svelte')).fakeRoute.page }));
vi.mock('$app/navigation', async () => {
	const { fakeRoute } = await import('$lib/testing/fakePage.svelte');
	return { goto: vi.fn((to: string, opts?: { replaceState?: boolean }) => fakeRoute.goto(to, opts)) };
});
vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), ...api }));

import Harness from '$lib/testing/DashboardHarness.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import { NARROW_QUERY } from '$lib/narrow.svelte';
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
	vi.clearAllMocks();
	localStorage.clear();
	orgSelection.clear();
	fakeRoute.reset('https://huddle.test/?new=1');
	api.getMe.mockResolvedValue(me);
	api.listOrganizations.mockResolvedValue([{ id: 'o-1', slug: 'acme', name: 'Acme' }]);
	// Refused (403): these tests are about a user with a team organization, not the first run (IMM-2737).
	api.ensurePersonalOrganization.mockReset().mockRejectedValue(new ApiError(403));
	api.listProjects.mockResolvedValue([proj()]);
	api.listActivity.mockResolvedValue([]);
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
	api.resumeSession.mockResolvedValue(detail(A, { status: 'idle' }));
	api.listProjectFiles.mockResolvedValue({ path: '', truncated: false, entries: [{ name: 'notes.md', kind: 'file', size: 4, mod_time: '2026-11-19T10:00:00Z' }, { name: 'docs', kind: 'dir', size: 0, mod_time: '2026-11-19T10:00:00Z' }] });
	api.listParticipants.mockResolvedValue({ participants: [], you: { state: 'joined', can_invite: false, can_manage: false } });
	api.listSessionInvitations.mockResolvedValue([]);
	api.listRequests.mockResolvedValue({ requests: [], truncated: false });
});
afterEach(() => {
	cleanup();
	setVisibility('visible');
	vi.useRealTimers();
	vi.unstubAllGlobals();
});

const OOM = 'kube: harness pod failed: OOMKilled exit 137';
const failedRow = (o: Partial<ReturnType<typeof row>> = {}) =>
	row({ id: B, title: 'Coding run', status: 'failed', state: 'failed', detail: OOM, updated_at: '2026-11-20T10:05:00Z', ...o });
const interruptedRow = (o: Partial<ReturnType<typeof row>> = {}) =>
	row({ id: C, title: 'Restarted run', status: 'interrupted', state: 'interrupted', updated_at: '2026-11-20T10:04:00Z', ...o });
const idleRow = () => row({ id: A, title: 'Live one', status: 'idle', state: 'idle', updated_at: '2026-11-20T10:09:00Z' });

/**
 * listActivity as the server answers it (IMM-2618): the open read gets the sessions with a run, the failed and
 * interrupted read gets those not dismissed, a read of stopped, failed and interrupted (History) gets every one, and a
 * look-up by id gets that one.
 */
function serve(rows: ReturnType<typeof row>[], dismissed: Set<string> = new Set()) {
	api.listActivity.mockImplementation(async (_c: unknown, q: { status?: string[]; dismissed?: string; session_id?: string; updated_since?: string }) => {
		if (q.session_id) return rows.filter((r) => r.id === q.session_id && !(q.dismissed === 'false' && dismissed.has(r.id)));
		if (q.status?.[0] === 'stopped') return rows.filter((r) => q.status!.includes(r.status));
		if (q.status?.includes('failed')) return rows.filter((r) => q.status!.includes(r.status) && !(q.dismissed === 'false' && dismissed.has(r.id)) && (!q.updated_since || r.updated_at >= q.updated_since));
		return rows.filter((r) => q.status!.includes(r.status));
	});
}
/** The Sessions list in the left pane (IMM-2939): wait until it has loaded. */
const ready = async () => {
	const pane = await screen.findByRole('complementary', { name: 'Sessions' });
	await waitFor(() => expect(within(pane).queryByText('Loading sessions…')).toBeNull());
	return pane;
};
const listTitles = () => Array.from(document.querySelectorAll('[data-testid="left-pane"] li[data-id] .name')).map((t) => t.textContent);

describe('failed and interrupted sessions open from their URL (IMM-2618)', () => {
	it('are listed in the sessions pane for 24 hours after their last update, with the idle ones (IMM-2858)', async () => {
		const ago = (h: number) => new Date(Date.now() - h * 3600_000).toISOString();
		serve([idleRow(), failedRow({ updated_at: ago(2) }), interruptedRow({ updated_at: ago(30) })]);
		render(Harness);
		await ready();
		expect(listTitles()).toEqual(['Live one', 'Coding run']);
	});

	it('opens a failed session read-only: its stream, no composer, and the reason', async () => {
		serve([failedRow()]);
		api.getSession.mockImplementation(async (_c: unknown, _p: string, id: string) => detail(id, { status: 'failed' }));
		fakeRoute.reset(`https://huddle.test/?session=${B}`);
		render(Harness);
		expect((await screen.findByTestId('failed-note')).textContent).toContain('failed');
		expect(screen.queryByRole('textbox', { name: 'Follow-up' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Send' })).toBeNull();
	});

	it('opens an interrupted session with its composer, which resumes it with a message', async () => {
		serve([interruptedRow()]);
		api.getSession.mockImplementation(async (_c: unknown, _p: string, id: string) => detail(id, { status: 'interrupted' }));
		fakeRoute.reset(`https://huddle.test/?session=${C}`);
		render(Harness);
		const box = await screen.findByRole('textbox', { name: 'Follow-up' });
		expect(box.hasAttribute('aria-disabled')).toBe(false);
		expect(box.getAttribute('aria-placeholder')).toBe('Message to resume');
		expect(screen.queryByTestId('failed-note')).toBeNull();
	});
});
