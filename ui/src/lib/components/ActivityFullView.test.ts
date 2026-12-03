import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, fireEvent, cleanup } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import ActivityFullView from './ActivityFullView.svelte';
import {
	ApiError,
	getSession,
	getMe,
	listActivity,
	listSessionEvents,
	type ActivitySession,
	type SessionDetail,
	type LabAgent,
	type Me,
	type Project
} from '$lib/api';

vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		getMe: vi.fn(),
		listActivity: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		// The panel's user directory: no real request from a test (IMM-2202).
		listUsers: vi.fn(async () => [])
	};
});

const gotoMock = vi.mocked(goto);
const meMock = vi.mocked(getMe);
const listMock = vi.mocked(listActivity);
const getMock = vi.mocked(getSession);
const eventsMock = vi.mocked(listSessionEvents);

const NOW = Date.parse('2026-11-15T12:00:00Z');
const ago = (s: number) => new Date(NOW - s * 1000).toISOString();
const S = 'aaaaaaaa-0000-4000-8000-000000000008';

const donk: Project = {
	id: 'p-donk',
	name: 'Donk',
	slug: 'donk',
	organization_id: 'org-b',
	organization_slug: 'beta',
	allowed_providers: null,
	created_by: 'u',
	default: null,
	created_at: ago(9000),
	updated_at: ago(9000)
};

const row: ActivitySession = {
	id: S,
	organization: { id: 'org-b', slug: 'beta', name: 'Beta' },
	project: { id: 'p-donk', slug: 'donk', name: 'Donk' },
	title: 'Canvas zoom regression',
	status: 'stopped',
	state: 'stopped',
	waiting: false,
	attention: false,
	lost: false,
	detail: '',
	provider_name: 'Anthropic',
	model: 'claude-opus-5-5',
	created_by: 'u-1',
	created_at: ago(1000),
	updated_at: ago(100),
	state_since: ago(720),
	sub_agents: [{ id: 's1', parent_id: 'root', name: 'Explore', model: 'h', state: 'done', waiting: false, detail: '', state_since: ago(60) }]
};

// The operator as migration 000030 leaves it: Admin, and Owner of the organization (IMM-2254).
const admin: Me = { id: 'u-1', name: 'A', email: '', avatar: '', roles: [{ role: 'Admin', domain: 'global' }, { role: 'Organization Owner', domain: 'org:org-b' }], multiple_organizations: true };

const agent = (id: string, name: string, children: LabAgent[] = []): LabAgent =>
	({ id, name, state: 'AGENT_STATE_WORKING', model: '', activity: '', children }) as unknown as LabAgent;

async function mount(agentID?: string, multiOrg = true) {
	// props: spelled out, since `target` is also one of render's own options.
	const r = render(ActivityFullView, {
		props: { project: donk, multiOrg, target: agentID ? { sessionID: S, agentID } : { sessionID: S } }
	});
	await vi.advanceTimersByTimeAsync(0);
	await vi.advanceTimersByTimeAsync(0);
	return r;
}

beforeEach(() => {
	vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
	vi.setSystemTime(NOW);
	vi.clearAllMocks();
	meMock.mockResolvedValue(admin);
	listMock.mockResolvedValue([row]);
	getMock.mockImplementation(
		async () =>
			({
				session: { id: S, status: 'running', title: row.title },
				messages: [],
				view: { roots: [agent('root', 'root', [agent('s1', 'Explore')])], lost: false }
			}) as unknown as SessionDetail
	);
	eventsMock.mockResolvedValue({ events: [], next_after_seq: 0 } as never);
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

describe('ActivityFullView (IMM-2187)', () => {
	it('asks the listing for this one session with every status, and shows it as a page', async () => {
		await mount();
		expect(listMock).toHaveBeenCalledWith(
			undefined,
			{ status: ['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped'], project_id: 'p-donk', session_id: S, limit: 1 },
			expect.objectContaining({ signal: expect.any(AbortSignal) })
		);
		expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Canvas zoom regression');
		expect(screen.getByRole('region', { name: 'Session' }).querySelector('.pill')?.textContent).toBe('Stopped');
		expect(getMock).toHaveBeenCalledWith(undefined, 'p-donk', S, expect.anything());
		// Stop is offered from /me for a session in flight.
		expect(screen.getByRole('button', { name: 'Stop' })).toBeTruthy();
	});

	it('has a breadcrumb to Sessions, the organization (with several) and the project', async () => {
		await mount();
		const crumb = screen.getByRole('navigation', { name: 'Breadcrumb' });
		expect([...crumb.querySelectorAll('a')].map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
			['Sessions', '/sessions'],
			['beta', '/orgs/beta'],
			['Donk', expect.stringMatching(/^\/projects\/[^/]+$/)]
		]);
		cleanup();
		await mount(undefined, false);
		const one = screen.getByRole('navigation', { name: 'Breadcrumb' });
		expect([...one.querySelectorAll('a')].map((a) => a.getAttribute('href'))).toEqual(['/sessions', expect.stringMatching(/^\/projects\/[^/]+$/)]);
	});

	it("goes to an agent's own URL when the tree picks it, and to the session's from a sub-agent", async () => {
		await mount();
		await fireEvent.click(screen.getByRole('button', { name: /Explore/ }));
		expect(gotoMock).toHaveBeenCalledWith(`/beta/donk/activity/${S}/agents/s1`);
		cleanup();
		await mount('s1');
		expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Explore');
		expect(screen.getByRole('link', { name: 'Canvas zoom regression' }).getAttribute('href')).toBe(`/beta/donk/activity/${S}`);
	});

	it('polls the row every 2.5 s, updating the header, and stops when the page goes away', async () => {
		const { unmount } = await mount();
		expect(listMock).toHaveBeenCalledTimes(1);
		listMock.mockResolvedValue([{ ...row, state: 'lost', status: 'running', lost: true }]);
		await vi.advanceTimersByTimeAsync(2500);
		expect(listMock).toHaveBeenCalledTimes(2);
		expect(document.querySelector('.pill')?.textContent).toBe('Not responding');
		unmount();
		await vi.advanceTimersByTimeAsync(10_000);
		expect(listMock).toHaveBeenCalledTimes(2);
	});

	it('says not found, and stops polling, when the project has no such session', async () => {
		listMock.mockResolvedValue([]);
		await mount();
		expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Not found');
		expect(getMock).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(10_000);
		expect(listMock).toHaveBeenCalledTimes(1);
	});

	it('says so and stops polling on 403, as the Activity page does', async () => {
		listMock.mockRejectedValue(new ApiError(403, 'GET /api/v1/activity'));
		await mount();
		expect(screen.getByRole('alert').textContent).toBe('You do not have permission to view activity.');
		await vi.advanceTimersByTimeAsync(10_000);
		expect(listMock).toHaveBeenCalledTimes(1);
	});

	it('keeps the page through a failed poll, saying so, and retries later', async () => {
		await mount();
		listMock.mockRejectedValue(new ApiError(503, 'GET /api/v1/activity'));
		await vi.advanceTimersByTimeAsync(2500);
		expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Canvas zoom regression');
		expect(screen.getByText('Could not load this session. Retrying.')).toBeTruthy();
		listMock.mockResolvedValue([row]);
		await vi.advanceTimersByTimeAsync(5000);
		expect(screen.queryByText('Could not load this session. Retrying.')).toBeNull();
	});
});
