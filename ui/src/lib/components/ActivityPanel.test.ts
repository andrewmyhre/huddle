import { tickFeed } from '$lib/testing/tickFeed';
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { setTickFeedMs as setFallbackPollMs } from '$lib/testing/tickFeed';
import { createListingFeed, setSharedListingFeed } from '$lib/listingFeed';
import { sourceFactory } from '$lib/testing/fakeEventSource';
import { render, screen, fireEvent, cleanup } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import ActivityPanel from './ActivityPanel.svelte';
import {
	ApiError,
	getSession,
	listSessionEvents,
	stopSession,
	answerPermission,
	answerQuestion,
	type ActivitySession,
	type SessionDetail,
	type LabAgent,
	type LabEvent,
	listUsers
} from '$lib/api';
import { panelLimits, resetPanelLimits, type ActivitySelection } from '$lib/activityPanel';

import { userDirectory } from '$lib/userDirectory.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getSession: vi.fn(), listSessionEvents: vi.fn(), stopSession: vi.fn(), answerPermission: vi.fn(), answerQuestion: vi.fn(), listUsers: vi.fn() };
});

const getMock = vi.mocked(getSession);
const eventsMock = vi.mocked(listSessionEvents);
const stopMock = vi.mocked(stopSession);
const answerPermMock = vi.mocked(answerPermission);
const answerQMock = vi.mocked(answerQuestion);

const NOW = Date.parse('2026-11-15T12:00:00Z');
const ago = (s: number) => new Date(NOW - s * 1000).toISOString();

const row: ActivitySession = {
	id: 'c8',
	organization: { id: 'org-b', slug: 'beta', name: 'Beta' },
	project: { id: 'p-donk', slug: 'donk', name: 'donk' },
	title: 'Canvas zoom regression',
	status: 'running',
	state: 'running',
	waiting: false,
	attention: true,
	lost: false,
	detail: '',
	provider_name: 'Anthropic',
	model: 'claude-opus-5-5',
	created_by: 'token:ci-agent',
	created_at: ago(1000),
	updated_at: ago(100),
	state_since: ago(720),
	sub_agents: [
		{ id: 's1', parent_id: 'root', name: 'Explore: zoom handlers', model: 'claude-haiku-5-5', state: 'done', waiting: false, detail: '', state_since: ago(540) },
		{ id: 's3', parent_id: 's1', name: 'Test runner', model: 'claude-haiku-5-5', state: 'waiting', waiting: true, detail: 'Bash: pnpm test --run', state_since: ago(120) }
	]
};

const agent = (id: string, name: string, children: LabAgent[] = []): LabAgent =>
	({ id, name, state: 'AGENT_STATE_WORKING', model: '', activity: '', children }) as unknown as LabAgent;
const view = { roots: [agent('root', 'root', [agent('s1', 'Explore: zoom handlers', [agent('s3', 'Test runner')])])], lost: false };

const detail = (status: string, v: unknown = view): SessionDetail =>
	({
		session: { id: 'c8', status, title: row.title },
		messages: [{ n: 1, message: 'Fix the zoom', sent_at: ago(900), turn_id: 't', completed_at: null, success: null, queued: false }],
		view: v
	}) as unknown as SessionDetail;

const toolEvent = (seq: number, agentID: string, what: string): LabEvent =>
	({
		seq,
		kind: 'tool_started',
		received_at: ago(800 - seq),
		event: { agent_event: { agent_id: agentID, tool_started: { tool_call_id: `t${seq}`, name: 'Bash', input_summary: what } } }
	}) as LabEvent;

/** The events the stub serves; the test appends to it to simulate new ones. */
let served: LabEvent[];

type Props = {
	agentID?: string;
	canStop?: boolean;
	fullView?: boolean;
	multiOrg?: boolean;
	onselect?: (s: ActivitySelection) => void;
	onclose?: () => void;
	onanswered?: () => void;
	hrefOf?: (s: ActivitySelection) => string;
};

async function mount(p: Props = {}) {
	const onselect = p.onselect ?? vi.fn();
	const onclose = p.onclose ?? vi.fn();
	const r = render(ActivityPanel, {
		row,
		agentID: p.agentID,
		multiOrg: p.multiOrg ?? false,
		now: NOW,
		meID: 'u-1',
		canStop: p.canStop ?? true,
		fullView: p.fullView ?? false,
		hrefOf: p.hrefOf,
		onselect,
		onclose,
		onanswered: p.onanswered
	});
	await vi.advanceTimersByTimeAsync(0);
	await vi.advanceTimersByTimeAsync(0);
	return { ...r, onselect, onclose };
}

/** Give the stream's scroller a size and a scroll position happy-dom does not lay out. */
function size(el: HTMLElement, m: { scrollHeight: number; clientHeight: number }) {
	Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => m.scrollHeight });
	Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => m.clientHeight });
}

beforeEach(() => {
	// The panel's reads were timed at 1.5 s; with no listing stream they are the slow fallback, kept at that cadence here.
	setFallbackPollMs(1500);
	vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
	vi.setSystemTime(NOW);
	userDirectory.clear();
	vi.mocked(listUsers).mockReset();
	vi.mocked(listUsers).mockResolvedValue([]);
	getMock.mockReset();
	eventsMock.mockReset();
	stopMock.mockReset();
	answerPermMock.mockReset();
	answerQMock.mockReset();
	served = [toolEvent(1, 'root', 'go test ./...'), toolEvent(2, 's1', 'rg zoomTo'), toolEvent(3, 's3', 'pnpm test --run')];
	getMock.mockImplementation(async () => detail('running'));
	eventsMock.mockImplementation(async (_c, _p, _id, after, limit) => {
		const events = served.filter((e) => e.seq > after).slice(0, limit ?? 50);
		return { events, next_after_seq: events.length ? events[events.length - 1].seq : after } as never;
	});
});

afterEach(() => {
	cleanup();
	setSharedListingFeed(tickFeed);
	setFallbackPollMs(2500);
	resetPanelLimits();
	vi.useRealTimers();
});

/** Open the collapsed row of a resolved prompt or question (IMM-2416). */
async function unfold(...els: (Element | null | undefined)[]) {
	for (const el of els) {
		const b = el?.querySelector('.fold');
		if (b) await fireEvent.click(b);
	}
}

/** Expand the collapsed runs of consecutive events so each event is a row (IMM-3105). */
async function expandRuns() {
	for (const b of document.querySelectorAll<HTMLElement>('button.runline[aria-expanded="false"]')) await fireEvent.click(b);
}

describe('ActivityPanel', () => {
	it('names the person who started the session, with the email and id in the tooltip (IMM-2202)', async () => {
		const ada = { subject: '700000000000000000001', name: 'Ada Example', email: 'ada@example.com' };
		vi.mocked(listUsers).mockResolvedValue([ada]);
		render(ActivityPanel, { row: { ...row, created_by: ada.subject }, multiOrg: false, now: NOW, meID: 'u-1', canStop: true, fullView: false, onselect: vi.fn(), onclose: vi.fn() });
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(vi.mocked(listUsers).mock.calls.flatMap((c) => c[1])).toEqual([ada.subject]);
		const who = document.querySelector('.meta .who') as HTMLElement;
		expect(who.textContent).toBe('started by Ada Example');
		expect(who.getAttribute('title')).toBe(`Started by Ada Example (ada@example.com \u00b7 ${ada.subject})`);
	});

	it('says "you" in the stream for a prompt the signed-in user answered (IMM-2202)', async () => {
		served = [
			{ seq: 1, kind: 'permission_requested', received_at: ago(800), event: { agent_event: { agent_id: 'root', permission_requested: { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{}' } } } } as LabEvent,
			{ seq: 2, kind: 'permission_resolved', received_at: ago(790), event: { agent_event: { agent_id: 'root', permission_resolved: { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answerer: 'u-1' } } } } as LabEvent
		];
		await mount();
		expect(document.querySelector('.stream .short')?.textContent).toBe('Allowed by you');
		await unfold(document.querySelector('.stream'));
		expect(document.querySelector('.stream')?.textContent).toContain('by you.');
	});

	it('does not ask the directory about a token, and shows it as is', async () => {
		await mount();
		expect(vi.mocked(listUsers)).not.toHaveBeenCalled();
		expect(document.querySelector('.meta .who')?.getAttribute('title')).toBe('Started by token:ci-agent');
	});

	it("heads the session with its state, project, who started it and time in state, and reads the session's whole stream", async () => {
		await mount();
		const panel = screen.getByRole('complementary', { name: 'Selected session' });
		expect(panel.querySelector('h2')?.textContent).toBe('Canvas zoom regression');
		// The fixture's root runs but a sub-agent waits: the pill is the rolled-up state (IMM-2233).
		expect(panel.querySelector('.pill')?.textContent).toBe('Waiting for input');
		const meta = [...panel.querySelectorAll('.meta > span')].map((s) => s.textContent);
		expect(meta).toEqual(['donk', 'claude-opus-5-5', 'started by token:ci-agent', '12m in this state']);
		expect(getMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8', expect.objectContaining({ signal: expect.any(AbortSignal) }));
		// The message and every agent's events.
		// Consecutive tool calls collapse into one run line (IMM-3105); expand it to read the members.
		expect([...panel.querySelectorAll('.entry')].map((e) => e.getAttribute('data-key'))).toEqual(['m1', 'run:e1']);
		await expandRuns();
		expect([...panel.querySelectorAll('.entry:not([data-testid="stream-run"])')].map((e) => e.getAttribute('data-key'))).toEqual(['m1', 'e1', 'e2', 'e3']);
		expect(panel.querySelector('.crumb')).toBeNull();
	});

	it('a session that stopped responding shows its pill with a diamond and says the harness is not responding (IMM-2157)', async () => {
		await mount();
		expect(document.querySelector('.pill')?.getAttribute('data-marker')).toBe('dot');
		expect(document.querySelector('header .lost')).toBeNull();
		cleanup();
		const r = render(ActivityPanel, {
			row: { ...row, state: 'lost', lost: true, attention: false },
			multiOrg: false,
			now: NOW,
			meID: 'u-1',
			canStop: true,
			fullView: false,
			onselect: vi.fn(),
			onclose: vi.fn()
		});
		await vi.advanceTimersByTimeAsync(0);
		const pill = r.container.querySelector('.pill');
		expect(pill?.textContent).toBe('Not responding');
		expect(pill?.getAttribute('data-marker')).toBe('diamond');
		expect(r.container.querySelector('header .lost')?.textContent).toBe(
			'The harness has stopped responding: nothing has arrived from it for longer than its heartbeat timeout.'
		);
	});

	it("a sub-agent that stopped responding gets the diamond and the note in its own panel (IMM-2157)", async () => {
		const lostRow = { ...row, sub_agents: [{ ...row.sub_agents[0], state: 'lost' as const }, row.sub_agents[1]] };
		const r = render(ActivityPanel, {
			row: lostRow,
			agentID: 's1',
			multiOrg: false,
			now: NOW,
			meID: 'u-1',
			canStop: true,
			fullView: false,
			onselect: vi.fn(),
			onclose: vi.fn()
		});
		await vi.advanceTimersByTimeAsync(0);
		expect(r.container.querySelector('.pill')?.getAttribute('data-marker')).toBe('diamond');
		expect(r.container.querySelector('header .lost')).not.toBeNull();
	});

	it('puts the organization in the meta line only with several organizations', async () => {
		await mount({ multiOrg: true });
		expect(document.querySelector('.meta .where')?.textContent).toBe('Beta / donk');
	});

	it("a sub-agent's panel shows its own events, its parent as starter, and links back to its session", async () => {
		const { onselect } = await mount({ agentID: 's3' });
		const panel = screen.getByRole('complementary', { name: 'Selected sub-agent' });
		expect(panel.querySelector('h2')?.textContent).toBe('Test runner');
		expect(panel.querySelector('.pill')?.textContent).toBe('Waiting for input');
		expect([...panel.querySelectorAll('.meta > span')].map((s) => s.textContent)).toEqual([
			'donk',
			'claude-haiku-5-5',
			'started by Explore: zoom handlers',
			'2m in this state'
		]);
		expect([...panel.querySelectorAll('.entry')].map((e) => e.getAttribute('data-key'))).toEqual(['e3']);
		await fireEvent.click(screen.getByRole('button', { name: 'Canvas zoom regression' }));
		expect(onselect).toHaveBeenCalledWith({ sessionID: 'c8' });
	});

	it('picking an agent in the tree switches the panel: a sub-agent by id, the root to the session', async () => {
		const { onselect } = await mount();
		const tree = screen.getByRole('list', { name: 'Agent tree' });
		const root = screen.getByRole('button', { name: 'root' });
		expect(root.getAttribute('aria-pressed')).toBe('true');
		expect(tree.querySelector('.card.selected')?.textContent).toContain('root');
		await fireEvent.click(screen.getByRole('button', { name: 'Test runner' }));
		expect(onselect).toHaveBeenLastCalledWith({ sessionID: 'c8', agentID: 's3' });
		await fireEvent.click(root);
		expect(onselect).toHaveBeenLastCalledWith({ sessionID: 'c8' });
	});

	it('marks the shown sub-agent in the tree', async () => {
		await mount({ agentID: 's1' });
		expect(screen.getByRole('button', { name: 'Explore: zoom handlers' }).getAttribute('aria-pressed')).toBe('true');
		expect(screen.getByRole('button', { name: 'root' }).getAttribute('aria-pressed')).toBe('false');
	});

	it('follows new events while at the end of the stream', async () => {
		await mount();
		const sc = screen.getByTestId('panel-stream');
		size(sc, { scrollHeight: 1000, clientHeight: 400 });
		sc.scrollTop = 600;
		await fireEvent.scroll(sc);
		size(sc, { scrollHeight: 1200, clientHeight: 400 });
		served.push(toolEvent(4, 'root', 'go vet ./...'));
		await vi.advanceTimersByTimeAsync(1500);
		await vi.advanceTimersByTimeAsync(0);
		await expandRuns();
		expect(document.querySelectorAll('.entry:not([data-testid="stream-run"])')).toHaveLength(5);
		expect(sc.scrollTop).toBe(1200);
		expect(screen.queryByRole('button', { name: /New events/ })).toBeNull();
	});

	it('scrolled up, keeps the place and shows the New events pill, which jumps to the end', async () => {
		await mount();
		const sc = screen.getByTestId('panel-stream');
		size(sc, { scrollHeight: 1000, clientHeight: 400 });
		sc.scrollTop = 100;
		await fireEvent.scroll(sc);
		size(sc, { scrollHeight: 1200, clientHeight: 400 });
		served.push(toolEvent(4, 'root', 'go vet ./...'));
		await vi.advanceTimersByTimeAsync(1500);
		await vi.advanceTimersByTimeAsync(0);
		expect(sc.scrollTop).toBe(100);
		const pill = screen.getByRole('button', { name: /New events/ });
		await fireEvent.click(pill);
		expect(sc.scrollTop).toBe(1200);
		expect(screen.queryByRole('button', { name: /New events/ })).toBeNull();
	});

	it('scrolled up, a poll with nothing new shows no pill', async () => {
		await mount();
		const sc = screen.getByTestId('panel-stream');
		size(sc, { scrollHeight: 1000, clientHeight: 400 });
		sc.scrollTop = 100;
		await fireEvent.scroll(sc);
		await vi.advanceTimersByTimeAsync(1500);
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.queryByRole('button', { name: /New events/ })).toBeNull();
	});

	it('offers Stop for a live session the caller may stop, and stops it', async () => {
		stopMock.mockResolvedValue(detail('stopped', null));
		await mount();
		const stop = screen.getByRole('button', { name: 'Stop' });
		getMock.mockImplementation(async () => detail('stopped', null));
		await fireEvent.click(stop);
		await vi.advanceTimersByTimeAsync(0);
		expect(stopMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8');
		expect(screen.queryByRole('button', { name: 'Stop' })).toBeNull();
	});

	it('disables Stop while the session is stopping, from its row or its live view (IMM-2263)', async () => {
		getMock.mockImplementation(async () => detail('running', { ...view, stopping: true }));
		await mount();
		const stop = screen.getByRole('button', { name: 'Stopping...' }) as HTMLButtonElement;
		expect(stop.disabled).toBe(true);
		await fireEvent.click(stop);
		expect(stopMock).not.toHaveBeenCalled();
		expect(screen.getByText('Stopping', { selector: '.pill' })).toBeTruthy();
	});

	it('disables Stop when only the row says stopping', async () => {
		getMock.mockImplementation(async () => detail('running'));
		const r = render(ActivityPanel, {
			row: { ...row, state: 'stopping', attention: false, sub_agents: [] },
			multiOrg: false,
			now: NOW,
			meID: 'u-1',
			canStop: true,
			fullView: false,
			onselect: vi.fn(),
			onclose: vi.fn()
		});
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		expect((screen.getByRole('button', { name: 'Stopping...' }) as HTMLButtonElement).disabled).toBe(true);
		r.unmount();
	});

	it('offers no Stop without permission, on an ended session, or on a sub-agent', async () => {
		await mount({ canStop: false });
		expect(screen.queryByRole('button', { name: 'Stop' })).toBeNull();
		cleanup();
		getMock.mockImplementation(async () => detail('stopped', null));
		await mount();
		expect(screen.queryByRole('button', { name: 'Stop' })).toBeNull();
		cleanup();
		getMock.mockImplementation(async () => detail('running'));
		await mount({ agentID: 's1' });
		expect(screen.queryByRole('button', { name: 'Stop' })).toBeNull();
	});

	it('says so when the server refuses to stop', async () => {
		stopMock.mockRejectedValue(new ApiError(403, 'POST stop'));
		await mount();
		await fireEvent.click(screen.getByRole('button', { name: 'Stop' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByRole('alert').textContent).toBe('You do not have permission to stop this session.');
	});

	it('tells an ended session from one on another server by the 409 detail (IMM-2466)', async () => {
		const conflict = (detail: string) => new ApiError(409, 'POST stop', { title: 'Conflict', status: 409, detail } as never);
		stopMock.mockRejectedValueOnce(conflict('the session is in flight on another server; try again shortly'));
		await mount();
		await fireEvent.click(screen.getByRole('button', { name: 'Stop' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByRole('alert').textContent).toBe('The session is in flight on another server; try again shortly');
		stopMock.mockRejectedValueOnce(conflict('the conversation has ended'));
		await fireEvent.click(screen.getByRole('button', { name: 'Stop' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByRole('alert').textContent).toBe('This session had already ended.');
	});

	it('renders Open full view at the full view path only when it is ready', async () => {
		await mount({ multiOrg: true, fullView: true, agentID: 's1' });
		expect(screen.getByRole('link', { name: /Open full view/ }).getAttribute('href')).toBe('/beta/donk/activity/c8/agents/s1');
		cleanup();
		await mount();
		expect(screen.queryByRole('link', { name: /Open full view/ })).toBeNull();
	});

	describe('as the full view page (IMM-2187)', () => {
		const hrefOf = (s: ActivitySelection) => `/donk/activity/${s.sessionID}${s.agentID ? `/agents/${s.agentID}` : ''}`;

		it('is a section headed by an h1, with focus on it, and no close button or Open full view', async () => {
			await mount({ hrefOf, fullView: true });
			const section = screen.getByRole('region', { name: 'Session' });
			expect(section.tagName).toBe('SECTION');
			expect(section.classList.contains('page')).toBe(true);
			const h1 = screen.getByRole('heading', { level: 1 });
			expect(h1.textContent).toBe('Canvas zoom regression');
			expect(document.activeElement).toBe(h1);
			expect(screen.queryByRole('complementary')).toBeNull();
			expect(screen.queryByRole('button', { name: 'Close panel' })).toBeNull();
			expect(screen.queryByRole('link', { name: /Open full view/ })).toBeNull();
			expect(screen.getByRole('button', { name: 'Stop' })).toBeTruthy();
		});

		it('moves focus to the heading when the link back to the session goes away with the switch', async () => {
			const r = await mount({ hrefOf, agentID: 's1' });
			const back = screen.getByRole('link', { name: 'Canvas zoom regression' });
			back.focus();
			expect(document.activeElement).toBe(back);
			// The page navigates; the panel is given the session.
			await r.rerender({ agentID: undefined });
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.queryByRole('link', { name: 'Canvas zoom regression' })).toBeNull();
			expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1 }));
		});

		it('leaves focus where it is when the control that switched stays (the tree)', async () => {
			const r = await mount({ hrefOf });
			const pick = screen.getByRole('button', { name: /Test runner/ });
			pick.focus();
			await r.rerender({ agentID: 's3' });
			await vi.advanceTimersByTimeAsync(0);
			expect(document.activeElement).toBe(pick);
		});

		it('ignores Escape', async () => {
			const { onclose } = await mount({ hrefOf });
			await fireEvent.keyDown(window, { key: 'Escape' });
			expect(onclose).not.toHaveBeenCalled();
		});

		it("a sub-agent's page links back to its session with a real link, and the tree still selects", async () => {
			const { onselect } = await mount({ hrefOf, agentID: 's1' });
			expect(screen.getByRole('region', { name: 'Sub-agent' })).toBeTruthy();
			const back = screen.getByRole('link', { name: 'Canvas zoom regression' });
			expect(back.getAttribute('href')).toBe('/donk/activity/c8');
			await fireEvent.click(screen.getByRole('button', { name: /Test runner/ }));
			expect(onselect).toHaveBeenCalledWith({ sessionID: 'c8', agentID: 's3' });
		});

		it('is not fixed full screen on a phone, unlike the side panel', () => {
			const src = readFileSync('src/lib/components/ActivityPanel.svelte', 'utf8');
			const phone = src.slice(src.indexOf('@media (max-width: 760px)'));
			expect(phone).not.toMatch(/\n\t\t\.panel\s*{/);
		});
	});

	describe('a sub-agent that is not there, and focus when controls go away (IMM-2187 review)', () => {
		it('says there is no such sub-agent, with a way back to the session, once everything is read', async () => {
			const { onselect } = await mount({ agentID: 'garbage' });
			expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('No such sub-agent');
			const note = screen.getByRole('status');
			expect(note.textContent).toContain('No such sub-agent in this session.');
			await fireEvent.click(screen.getByRole('button', { name: 'Go to the session' }));
			expect(onselect).toHaveBeenCalledWith({ sessionID: 'c8' });
		});

		it('on the full view page the way back is a link', async () => {
			await mount({ agentID: 'garbage', hrefOf: (s) => `/donk/activity/${s.sessionID}` });
			expect(screen.getByRole('link', { name: 'Go to the session' }).getAttribute('href')).toBe('/donk/activity/c8');
		});

		it('is not shown for an agent with events of its own, though nothing names it', async () => {
			served = [...served, toolEvent(4, 'old-agent', 'ls')];
			await mount({ agentID: 'old-agent' });
			expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('old-agent');
			expect(screen.queryByText(/No such sub-agent/)).toBeNull();
		});

		it("keeps a sub-agent's last known name and model when the session ends and the live view goes", async () => {
			const r = await mount({ agentID: 's1' });
			expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('Explore: zoom handlers');
			getMock.mockImplementation(async () => detail('idle', null));
			await r.rerender({ row: { ...row, status: 'idle', state: 'idle', sub_agents: [] } });
			await vi.advanceTimersByTimeAsync(1500);
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('Explore: zoom handlers');
			expect([...document.querySelectorAll('.meta > span')].map((s) => s.textContent)).toContain('claude-haiku-5-5');
			expect(screen.queryByText(/No such sub-agent/)).toBeNull();
		});

		it('moves focus to the heading when Stop goes away as the session ends', async () => {
			stopMock.mockResolvedValue(detail('stopped', null));
			await mount();
			const stop = screen.getByRole('button', { name: 'Stop' });
			stop.focus();
			getMock.mockImplementation(async () => detail('stopped', null));
			await fireEvent.click(stop);
			await vi.advanceTimersByTimeAsync(0);
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.queryByRole('button', { name: 'Stop' })).toBeNull();
			expect(document.activeElement).toBe(screen.getByRole('heading', { level: 2 }));
		});

		it('does not take focus a poll did not remove: none in the page, or focus elsewhere', async () => {
			await mount();
			(document.activeElement as HTMLElement).blur();
			getMock.mockImplementation(async () => detail('running', { ...view, roots: [] }));
			await vi.advanceTimersByTimeAsync(1500);
			await vi.advanceTimersByTimeAsync(0);
			expect(document.activeElement).toBe(document.body);
			cleanup();
			getMock.mockImplementation(async () => detail('running'));
			await mount();
			screen.getByRole('button', { name: /Test runner/ }).focus();
			const outside = document.createElement('input');
			document.body.append(outside);
			outside.focus();
			getMock.mockImplementation(async () => detail('idle', null));
			await vi.advanceTimersByTimeAsync(1500);
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.queryByRole('button', { name: /Test runner/ })).toBeNull();
			expect(document.activeElement).toBe(outside);
			outside.remove();
		});

		it('moves focus to the heading when a focused tree button goes away with the live view', async () => {
			await mount();
			screen.getByRole('button', { name: /Test runner/ }).focus();
			getMock.mockImplementation(async () => detail('idle', null));
			await vi.advanceTimersByTimeAsync(1500);
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.queryByRole('button', { name: /Test runner/ })).toBeNull();
			expect(document.activeElement).toBe(screen.getByRole('heading', { level: 2 }));
		});
	});

	it('closes from the close button and from Escape', async () => {
		const { onclose } = await mount();
		await fireEvent.click(screen.getByRole('button', { name: 'Close panel' }));
		expect(onclose).toHaveBeenCalledTimes(1);
		await fireEvent.keyDown(window, { key: 'Escape' });
		expect(onclose).toHaveBeenCalledTimes(2);
	});

	it('polls while live and stops once unmounted, aborting the read in flight', async () => {
		const { unmount } = await mount();
		expect(getMock).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(1500);
		expect(getMock).toHaveBeenCalledTimes(2);
		let signal: AbortSignal | undefined;
		getMock.mockImplementation(async (_c, _p, _id, opts) => {
			signal = opts?.signal;
			return new Promise(() => {});
		});
		await vi.advanceTimersByTimeAsync(1500);
		expect(getMock).toHaveBeenCalledTimes(3);
		unmount();
		expect(signal?.aborted).toBe(true);
		expect(vi.getTimerCount()).toBe(0);
		await vi.advanceTimersByTimeAsync(10_000);
		expect(getMock).toHaveBeenCalledTimes(3);
	});

	it('reads the session on a listing signal and makes no timed request while the stream is up (IMM-2649)', async () => {
		const src = sourceFactory();
		setSharedListingFeed(createListingFeed({ create: src.create, doc: { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} } }));
		const { unmount } = await mount();
		src.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		const settled = getMock.mock.calls.length;
		const settledEvents = eventsMock.mock.calls.length;
		await vi.advanceTimersByTimeAsync(10 * 60_000); // a long quiet: nothing reads on a timer
		expect(getMock.mock.calls.length).toBe(settled);
		expect(eventsMock.mock.calls.length).toBe(settledEvents);
		src.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock.mock.calls.length).toBe(settled + 1);
		unmount();
		src.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock.mock.calls.length).toBe(settled + 1);
	});

	it('stops polling once the session has ended', async () => {
		getMock.mockImplementation(async () => detail('idle', null));
		await mount();
		await vi.advanceTimersByTimeAsync(10_000);
		expect(getMock).toHaveBeenCalledTimes(1);
		expect(screen.getByText('No live view: this session has ended.')).toBeTruthy();
	});

	it('shows a 5xx, keeps what it read, and reads again on the next signal', async () => {
		await mount();
		getMock.mockRejectedValueOnce(new ApiError(503, 'GET'));
		await vi.advanceTimersByTimeAsync(1500);
		expect(getMock).toHaveBeenCalledTimes(2);
		expect(screen.getByText('Could not read this session. Retrying.')).toBeTruthy();
		await vi.advanceTimersByTimeAsync(1500);
		expect(getMock).toHaveBeenCalledTimes(3);
	});

	it('moves focus to its heading on open, so the next Tab is inside the panel', async () => {
		await mount();
		expect(document.activeElement?.tagName).toBe('H2');
		expect(document.activeElement?.textContent).toBe('Canvas zoom regression');
		expect(screen.getByRole('group', { name: 'Agents' })).toBeTruthy();
	});

	it('ignores Escape that something else used, or that comes from a form control', async () => {
		const { onclose } = await mount();
		const used = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true });
		used.preventDefault();
		window.dispatchEvent(used);
		const select = document.createElement('select');
		document.body.appendChild(select);
		await fireEvent.keyDown(select, { key: 'Escape' });
		select.remove();
		expect(onclose).not.toHaveBeenCalled();
		await fireEvent.keyDown(document.body, { key: 'Escape' });
		expect(onclose).toHaveBeenCalledTimes(1);
	});

	it('stops polling on 404 and says the session is gone', async () => {
		getMock.mockRejectedValue(new ApiError(404, 'GET'));
		await mount();
		await vi.advanceTimersByTimeAsync(10_000);
		expect(getMock).toHaveBeenCalledTimes(1);
		expect(screen.getByText('This session no longer exists.')).toBeTruthy();
	});

	it('reads again at once after Stop, without waiting for the next tick', async () => {
		stopMock.mockResolvedValue(detail('stopped', null));
		await mount();
		await vi.advanceTimersByTimeAsync(500);
		const before = getMock.mock.calls.length;
		getMock.mockImplementation(async () => detail('stopped', null));
		await fireEvent.click(screen.getByRole('button', { name: 'Stop' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock.mock.calls.length).toBe(before + 1);
	});

	it('pages through more than one full events page in a single poll', async () => {
		// A page of 15 (not 500): one full page and one event more is 16 rows, not 501 jsdom rows (IMM-2853).
		panelLimits.page = 15;
		served = Array.from({ length: panelLimits.page + 1 }, (_, i) => toolEvent(i + 1, 'root', `step ${i + 1}`));
		await mount();
		expect(eventsMock).toHaveBeenCalledTimes(2);
		expect(eventsMock.mock.calls.map((c) => c[3])).toEqual([0, panelLimits.page]);
		await expandRuns();
		expect(document.querySelectorAll('.entry:not([data-testid="stream-run"])')).toHaveLength(panelLimits.page + 2);
	});

	it('starts reading again when the listing shows an ended session running (a resume)', async () => {
		getMock.mockImplementation(async () => detail('idle', null));
		const { rerender } = await mount();
		await vi.advanceTimersByTimeAsync(5000);
		expect(getMock).toHaveBeenCalledTimes(1);
		getMock.mockImplementation(async () => detail('running'));
		await rerender({ row: { ...row, status: 'running' } });
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock).toHaveBeenCalledTimes(2);
		// An ended session listed idle (as ended ones are stored) is not a resume.
		cleanup();
		getMock.mockReset();
		getMock.mockImplementation(async () => detail('idle', null));
		const second = await mount();
		await second.rerender({ row: { ...row, status: 'idle', state: 'idle' } });
		await vi.advanceTimersByTimeAsync(5000);
		expect(getMock).toHaveBeenCalledTimes(1);
	});

	it('opens full screen on a phone (mockup v5: 760px and under)', () => {
		// happy-dom applies no media queries, so this reads the rule itself;
		// the headless check measures it (panel x 0, width = window).
		const src = readFileSync('src/lib/components/ActivityPanel.svelte', 'utf8');
		const phone = src.slice(src.indexOf('@media (max-width: 760px)'));
		expect(phone).toMatch(/\.panel:not\(\.page\)\s*{[^}]*position: fixed;[^}]*inset: 0;/);
	});

	describe('the sub-agent task (IMM-2207)', () => {
		const spawn = (seq: number, agentID: string, callID: string): LabEvent =>
			({ seq, kind: 'agent_started', received_at: ago(800), event: { agent_event: { agent_id: agentID, agent_started: { parent_agent_id: 'root', parent_tool_call_id: callID } } } }) as LabEvent;
		const agentCall = (seq: number, callID: string, input: object): LabEvent =>
			({ seq, kind: 'tool_started', received_at: ago(800), event: { agent_event: { agent_id: 'root', tool_started: { tool_call_id: callID, name: 'Agent', input_summary: JSON.stringify(input) } } } }) as LabEvent;

		it('shows the task above the stream, with no toggle when it is short', async () => {
			served = [agentCall(1, 'tc1', { prompt: 'Find the wheel handlers.' }), spawn(2, 's1', 'tc1'), toolEvent(3, 's1', 'rg zoomTo')];
			await mount({ agentID: 's1' });
			const t = screen.getByTestId('panel-task');
			expect(t.querySelector('.task-text')?.textContent).toBe('Find the wheel handlers.');
			expect(t.textContent).toContain('Task from the root agent');
			expect(t.querySelector('button')).toBeNull();
		});

		it('clips a long task, and Show all reads it whole', async () => {
			const long = 'word '.repeat(60).trim();
			served = [agentCall(1, 'tc1', { prompt: long }), spawn(2, 's1', 'tc1')];
			await mount({ agentID: 's1' });
			const text = screen.getByTestId('panel-task').querySelector('.task-text') as HTMLElement;
			expect(text.classList.contains('open')).toBe(false);
			const btn = screen.getByRole('button', { name: 'Show all' });
			expect(btn.getAttribute('aria-expanded')).toBe('false');
			await fireEvent.click(btn);
			expect(text.classList.contains('open')).toBe(true);
			expect(text.textContent).toBe(long);
			await fireEvent.click(screen.getByRole('button', { name: 'Show less' }));
			expect(text.classList.contains('open')).toBe(false);
		});

		it('starts clipped again when another agent is shown', async () => {
			const long = 'word '.repeat(60).trim();
			served = [agentCall(1, 'tc1', { prompt: long }), spawn(2, 's1', 'tc1'), agentCall(3, 'tc2', { prompt: long }), spawn(4, 's3', 'tc2')];
			const r = await mount({ agentID: 's1' });
			await fireEvent.click(screen.getByRole('button', { name: 'Show all' }));
			await r.rerender({ agentID: 's3' });
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.getByRole('button', { name: 'Show all' }).getAttribute('aria-expanded')).toBe('false');
		});

		it('shows no block for a sub-agent with no recorded task, and none on the session', async () => {
			served = [toolEvent(1, 'root', 'x'), spawn(2, 's1', '')];
			const a = await mount({ agentID: 's1' });
			expect(screen.queryByTestId('panel-task')).toBeNull();
			a.unmount();
			served = [agentCall(1, 'tc1', { prompt: 'p' }), spawn(2, 's1', 'tc1')];
			await mount();
			expect(screen.queryByTestId('panel-task')).toBeNull();
		});

		it('offers Show all for four short lines, which the text length alone would not', async () => {
			served = [agentCall(1, 'tc1', { prompt: 'a\nb\nc\nd' }), spawn(2, 's1', 'tc1')];
			await mount({ agentID: 's1' });
			expect(screen.getByRole('button', { name: 'Show all' })).toBeTruthy();
		});

		it('offers no Show all for three short lines', async () => {
			served = [agentCall(1, 'tc1', { prompt: 'a\nb\nc' }), spawn(2, 's1', 'tc1')];
			await mount({ agentID: 's1' });
			expect(screen.queryByRole('button', { name: 'Show all' })).toBeNull();
		});

		describe('with a laid-out DOM', () => {
			let heights: { scroll: number; client: number };
			const protoScroll = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollHeight');
			const protoClient = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'clientHeight');
			beforeEach(() => {
				heights = { scroll: 60, client: 60 };
				const isTask = (el: HTMLElement) => el.classList.contains('task-text');
				Object.defineProperty(HTMLElement.prototype, 'scrollHeight', {
					configurable: true,
					get(this: HTMLElement) {
						return isTask(this) ? (this.classList.contains('open') ? heights.client : heights.scroll) : (protoScroll?.get?.call(this) ?? 0);
					}
				});
				Object.defineProperty(HTMLElement.prototype, 'clientHeight', {
					configurable: true,
					get(this: HTMLElement) {
						return isTask(this) ? heights.client : (protoClient?.get?.call(this) ?? 0);
					}
				});
			});
			afterEach(() => {
				if (protoScroll) Object.defineProperty(HTMLElement.prototype, 'scrollHeight', protoScroll);
				else delete (HTMLElement.prototype as unknown as Record<string, unknown>).scrollHeight;
				if (protoClient) Object.defineProperty(HTMLElement.prototype, 'clientHeight', protoClient);
				else delete (HTMLElement.prototype as unknown as Record<string, unknown>).clientHeight;
			});

			it('offers Show all for a short task that wraps past its box', async () => {
				heights = { scroll: 96, client: 60 };
				served = [agentCall(1, 'tc1', { prompt: 'Short but wraps on a phone.' }), spawn(2, 's1', 'tc1')];
				await mount({ agentID: 's1' });
				expect(screen.getByRole('button', { name: 'Show all' })).toBeTruthy();
			});

			it('offers none for a long task that fits, the measurement beating the text length', async () => {
				served = [agentCall(1, 'tc1', { prompt: 'word '.repeat(60).trim() }), spawn(2, 's1', 'tc1')];
				await mount({ agentID: 's1' });
				expect(screen.queryByRole('button', { name: 'Show all' })).toBeNull();
			});

			it('measures again when the window is resized, and keeps Show less while open', async () => {
				served = [agentCall(1, 'tc1', { prompt: 'Wraps only when narrow.' }), spawn(2, 's1', 'tc1')];
				await mount({ agentID: 's1' });
				expect(screen.queryByRole('button', { name: 'Show all' })).toBeNull();
				heights = { scroll: 96, client: 60 };
				window.dispatchEvent(new Event('resize'));
				await vi.advanceTimersByTimeAsync(0);
				const btn = screen.getByRole('button', { name: 'Show all' });
				await fireEvent.click(btn);
				expect(screen.getByRole('button', { name: 'Show less' })).toBeTruthy();
				// Open, the text is not clamped, so a resize does not take Show less away.
				heights = { scroll: 60, client: 60 };
				window.dispatchEvent(new Event('resize'));
				await vi.advanceTimersByTimeAsync(0);
				expect(screen.getByRole('button', { name: 'Show less' })).toBeTruthy();
				// Closed again, it is measured again: it fits, so no button.
				await fireEvent.click(screen.getByRole('button', { name: 'Show less' }));
				expect(screen.queryByRole('button', { name: 'Show all' })).toBeNull();
			});
		});

		it('labels a description as a summary, and a prompt not', async () => {
			served = [agentCall(1, 'tc1', { description: 'Run tests', prompt: '  ' }), spawn(2, 's1', 'tc1')];
			const a = await mount({ agentID: 's1' });
			expect(screen.getByTestId('panel-task').querySelector('.task-label')?.textContent?.replace(/\s+/g, ' ').trim()).toBe(
				'Task from the root agent (summary)'
			);
			expect(screen.getByTestId('panel-task').querySelector('.task-text')?.textContent).toBe('Run tests');
			a.unmount();
			served = [agentCall(1, 'tc1', { description: 'Run tests', prompt: 'Run all the tests.' }), spawn(2, 's1', 'tc1')];
			await mount({ agentID: 's1' });
			expect(screen.getByTestId('panel-task').querySelector('.task-label')?.textContent?.replace(/\s+/g, ' ').trim()).toBe(
				'Task from the root agent'
			);
		});

		it('names the text it controls and labels the group, with no name on the paragraph', async () => {
			served = [agentCall(1, 'tc1', { prompt: 'a\nb\nc\nd' }), spawn(2, 's1', 'tc1')];
			await mount({ agentID: 's1' });
			const group = screen.getByRole('group', { name: /^Task from the root agent/ });
			const text = group.querySelector('.task-text') as HTMLElement;
			expect(text.getAttribute('aria-labelledby')).toBeNull();
			expect(screen.getByRole('button', { name: 'Show all' }).getAttribute('aria-controls')).toBe(text.id);
			expect(text.id).not.toBe('');
		});

		it('clips every task rule in CSS: three lines closed, a bounded scroll open', () => {
			const src = readFileSync('src/lib/components/ActivityPanel.svelte', 'utf8');
			expect(src).toMatch(/\.task-text\s*{[^}]*-webkit-line-clamp: 3;/);
			expect(src).toMatch(/\.task-text\.open\s*{[^}]*max-height: 12rem;[^}]*overflow-y: auto;/);
		});
	});
});

describe('ActivityPanel prompts and questions (IMM-2208)', () => {
	const permReq = (id: string, answered = false) => ({
		request_id: id,
		tool_call_id: `call-${id}`,
		tool_name: 'Bash',
		input_json: '{"command":"pnpm test --run"}',
		input_truncated: false,
		answered,
		suggestions: []
	});
	const questionReq = (id: string) => ({
		request_id: id,
		tool_call_id: `call-${id}`,
		answered: false,
		questions: [{ question: 'Which colour?', header: 'Colour', multi_select: false, options: [{ label: 'Red', description: '' }, { label: 'Blue', description: '' }] }]
	});
	const agentWith = (id: string, name: string, extra: Record<string, unknown>, children: LabAgent[] = []) =>
		({ ...agent(id, name, children), ...extra }) as LabAgent;
	const requested = (seq: number, agentID: string, id: string): LabEvent =>
		({ seq, kind: 'permission_requested', received_at: ago(500), event: { agent_event: { agent_id: agentID, permission_requested: { request_id: id, tool_call_id: `call-${id}`, tool_name: 'Bash', input_json: '{"command":"pnpm test --run"}' } } } }) as LabEvent;
	const asked = (seq: number, agentID: string, id: string): LabEvent =>
		({ seq, kind: 'question_asked', received_at: ago(500), event: { agent_event: { agent_id: agentID, question_asked: { request_id: id, tool_call_id: `call-${id}`, questions: [{ question: 'Which colour?', header: 'Colour', options: [{ label: 'Red' }, { label: 'Blue' }] }] } } } }) as LabEvent;
	const resolved = (seq: number, agentID: string, id: string): LabEvent =>
		({ seq, kind: 'permission_resolved', received_at: ago(400), event: { agent_event: { agent_id: agentID, permission_resolved: { request_id: id, outcome: 'PERMISSION_OUTCOME_ALLOWED', answerer: 'someone-else' } } } }) as LabEvent;
	const holding = (v: Record<string, unknown>) => ({
		roots: [agentWith('root', 'root', v.root as Record<string, unknown> ?? {}, [agentWith('s1', 'Explore: zoom handlers', {}, [agentWith('s3', 'Test runner', v.sub as Record<string, unknown> ?? {})])])],
		lost: false
	});
	const allow = () => screen.getByRole('button', { name: 'Allow' });

	it("allows a root agent's prompt through the session's route, then reads again and nudges the page", async () => {
		served = [requested(1, 'root', 'r1')];
		getMock.mockImplementation(async () => detail('running', holding({ root: { permission_requests: [permReq('r1')] } })));
		answerPermMock.mockResolvedValue(undefined);
		const onanswered = vi.fn();
		await mount({ onanswered });
		const reads = getMock.mock.calls.length;
		await fireEvent.click(allow());
		expect(answerPermMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8', 'r1', { allow: true });
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock.mock.calls.length).toBeGreaterThan(reads);
		expect(onanswered).toHaveBeenCalledTimes(1);
	});

	it('denies with a reason', async () => {
		served = [requested(1, 'root', 'r1')];
		getMock.mockImplementation(async () => detail('running', holding({ root: { permission_requests: [permReq('r1')] } })));
		answerPermMock.mockResolvedValue(undefined);
		await mount();
		await fireEvent.input(screen.getByRole('textbox'), { target: { value: 'not that' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Deny' }));
		expect(answerPermMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8', 'r1', { allow: false, message: 'not that' });
	});

	it('shows a caller who cannot answer (no stop role) the prompt and the question with no buttons (IMM-2847)', async () => {
		served = [requested(1, 'root', 'r1'), asked(2, 'root', 'q1')];
		getMock.mockImplementation(async () => detail('running', holding({ root: { permission_requests: [permReq('r1')], question_requests: [questionReq('q1')] } })));
		await mount({ canStop: false });
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Deny' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Send answer' })).toBeNull();
		expect(answerPermMock).not.toHaveBeenCalled();
		// The same prompt for a caller who may answer has its buttons: the gate is the role, not the data.
		cleanup();
		await mount({ canStop: true });
		expect(allow()).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Deny' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Send answer' })).toBeTruthy();
	});

	it("answers a sub-agent's prompt in its own panel, and shows the root's prompt nowhere there", async () => {
		served = [requested(1, 'root', 'r1'), requested(2, 's3', 'r3')];
		getMock.mockImplementation(async () =>
			detail('running', holding({ root: { permission_requests: [permReq('r1')] }, sub: { permission_requests: [permReq('r3')] } }))
		);
		answerPermMock.mockResolvedValue(undefined);
		await mount({ agentID: 's3' });
		expect(document.querySelectorAll('[aria-label="Permission prompt"]')).toHaveLength(1);
		await fireEvent.click(allow());
		expect(answerPermMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8', 'r3', { allow: true });
	});

	it("answers a question with an option, and sends free text through the question route", async () => {
		served = [asked(1, 's3', 'q1')];
		getMock.mockImplementation(async () => detail('running', holding({ sub: { question_requests: [questionReq('q1')] } })));
		answerQMock.mockResolvedValue(undefined);
		await mount({ agentID: 's3' });
		await fireEvent.click(screen.getByRole('radio', { name: /Blue/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Send answer' }));
		expect(answerQMock).toHaveBeenCalledTimes(1);
		expect(answerQMock.mock.calls[0].slice(0, 4)).toEqual([undefined, 'p-donk', 'c8', 'q1']);
		expect(JSON.stringify(answerQMock.mock.calls[0][4])).toContain('Blue');
	});

	it('sends free text as the answer', async () => {
		served = [asked(1, 'root', 'q1')];
		getMock.mockImplementation(async () => detail('running', holding({ root: { question_requests: [questionReq('q1')] } })));
		answerQMock.mockResolvedValue(undefined);
		await mount();
		await fireEvent.focus(screen.getByLabelText('Your own answer'));
		await fireEvent.input(screen.getByLabelText('Your own answer'), { target: { value: 'teal' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Send answer' }));
		expect(JSON.stringify(answerQMock.mock.calls[0][4])).toContain('teal');
	});

	it('drops the controls without an answer or an error when it is answered elsewhere', async () => {
		served = [requested(1, 'root', 'r1')];
		let held = true;
		getMock.mockImplementation(async () => detail('running', holding(held ? { root: { permission_requests: [permReq('r1')] } } : {})));
		await mount();
		expect(allow()).toBeTruthy();
		held = false;
		served = [...served, resolved(2, 'root', 'r1')];
		await vi.advanceTimersByTimeAsync(2000);
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Deny' })).toBeNull();
		expect(document.querySelector('[role="alert"]')).toBeNull();
		expect(document.querySelector('.short')?.textContent).toBe('Allowed by someone-else');
		await fireEvent.click(document.querySelector('.fold')!);
		expect(document.querySelector('.outcome')?.textContent).toBe('Allowed by someone-else.');
		expect(answerPermMock).not.toHaveBeenCalled();
	});

	it.each([409, 404])('says so on a %i for a stale prompt, and reads again so it closes', async (status) => {
		served = [requested(1, 'root', 'r1')];
		let held = true;
		getMock.mockImplementation(async () => detail('running', holding(held ? { root: { permission_requests: [permReq('r1')] } } : {})));
		answerPermMock.mockImplementation(async () => {
			held = false;
			throw new ApiError(status, 'POST x', undefined);
		});
		const onanswered = vi.fn();
		await mount({ onanswered });
		await fireEvent.click(allow());
		await vi.advanceTimersByTimeAsync(0);
		expect(document.querySelector('[role="alert"]')?.textContent).toBe('This prompt can no longer be answered.');
		expect(onanswered).toHaveBeenCalledTimes(1);
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
	});

	it('does not read again for a 403, and says the caller may not answer', async () => {
		served = [requested(1, 'root', 'r1')];
		getMock.mockImplementation(async () => detail('running', holding({ root: { permission_requests: [permReq('r1')] } })));
		answerPermMock.mockRejectedValue(new ApiError(403, 'POST x', undefined));
		const onanswered = vi.fn();
		await mount({ onanswered });
		await fireEvent.click(allow());
		await vi.advanceTimersByTimeAsync(0);
		expect(document.querySelector('[role="alert"]')?.textContent).toBe('You do not have permission to answer this prompt.');
		expect(onanswered).not.toHaveBeenCalled();
	});

	it('shows no controls for a prompt the live view no longer holds', async () => {
		served = [requested(1, 'root', 'r1')];
		await mount();
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
		expect(document.querySelector('.outcome')?.textContent).toContain('Not answerable now');
	});
});

describe('a panel left open holds a bounded number of events (IMM-2823)', () => {
	// Small limits: the guards are the real ones, and 1,000 jsdom rows take seconds under CI load (IMM-2853).
	const CAP = 20;
	const SLACK = 5;
	const TOTAL = 100;
	// Below the fixture, so a first read is several pages and the trim runs inside the paging loop.
	const PAGE = 15;
	beforeEach(() => {
		panelLimits.cap = CAP;
		panelLimits.slack = SLACK;
		panelLimits.page = PAGE;
	});
	afterEach(() => {
		resetPanelLimits();
	});
	const many = (n: number) => Array.from({ length: n }, (_, i) => toolEvent(i + 1, 'root', `step ${i + 1}`));

	it('opens on the newest events, not the whole history, and says where the rest are', async () => {
		// The newest 2 * CAP of TOTAL events are served, and CAP of them are held (a read from 0 would take all of them).
		served = many(TOTAL).slice(TOTAL - 2 * CAP);
		const d = detail('running');
		// A finished message, sent before the oldest event held.
		const messages = d.messages.map((m) => ({ ...m, completed_at: ago(850), success: true }));
		getMock.mockImplementation(async () => ({ ...d, messages, session: { ...d.session, last_seq: TOTAL } }) as SessionDetail);
		await mount();
		await expandRuns();
		expect(eventsMock.mock.calls[0][3]).toBe(TOTAL - CAP);
		expect(document.querySelectorAll('.entry:not([data-testid="stream-run"])')).toHaveLength(CAP);
		const note = screen.getByTestId('panel-older');
		expect(note.textContent).toContain('Earlier events are on the session page.');
		expect(note.querySelector('a')?.getAttribute('href')).toContain('session=c8');
		// The message was sent before the oldest event held: it is with the older history, not alone at the top.
		expect(document.querySelector('.stream')?.textContent).not.toContain('Fix the zoom');
	});

	it('drops the oldest past cap + slack as events keep arriving', async () => {
		served = many(CAP + SLACK);
		await mount();
		await expandRuns();
		expect(document.querySelectorAll('.entry:not([data-testid="stream-run"])')).toHaveLength(CAP + SLACK + 1);
		expect(screen.queryByTestId('panel-older')).toBeNull();
		served.push(toolEvent(CAP + SLACK + 1, 'root', 'one more'));
		await vi.advanceTimersByTimeAsync(1500);
		await expandRuns();
		// The newest CAP events, and the running message (the present, however old).
		expect(document.querySelectorAll('.entry:not([data-testid="stream-run"])')).toHaveLength(CAP + 1);
		expect(document.querySelector('.stream')?.textContent).toContain('one more');
		expect(screen.getByTestId('panel-older')).toBeTruthy();
	});

	it('a sub-agent not among the events held is not said to be missing', async () => {
		served = many(TOTAL).slice(TOTAL - 2 * CAP);
		getMock.mockImplementation(async () => ({ ...detail('running', null), session: { ...detail('running').session, last_seq: TOTAL } }) as SessionDetail);
		await mount({ agentID: 'gone' });
		expect(screen.queryAllByText(/No such sub-agent/)).toHaveLength(0);
	});
});
