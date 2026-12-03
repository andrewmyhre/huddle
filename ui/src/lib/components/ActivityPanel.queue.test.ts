import { tickFeed } from '$lib/testing/tickFeed';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { setTickFeedMs as setFallbackPollMs } from '$lib/testing/tickFeed';
import { setSharedListingFeed } from '$lib/listingFeed';
import ActivityPanel from './ActivityPanel.svelte';
import { cancelQueuedRequest, getSession, listRequests, listSessionEvents, listUsers, processNextRequest, type ActivitySession, type RequestItem, type SessionDetail } from '$lib/api';
import { userDirectory } from '$lib/userDirectory.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn(), processNextRequest: vi.fn(), cancelQueuedRequest: vi.fn(), listUsers: vi.fn() };
});

const getMock = vi.mocked(getSession);
const requestsMock = vi.mocked(listRequests);
const moveMock = vi.mocked(processNextRequest);
const cancelMock = vi.mocked(cancelQueuedRequest);

const NOW = Date.parse('2026-11-15T12:00:00Z');
const ago = (s: number) => new Date(NOW - s * 1000).toISOString();

const row = {
	id: 'c8',
	organization: { id: 'org-b', slug: 'beta', name: 'Beta' },
	project: { id: 'p-donk', slug: 'donk', name: 'donk' },
	title: 'Canvas zoom regression',
	status: 'running',
	state: 'running',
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
	sub_agents: []
} as unknown as ActivitySession;

const message = (n: number, text: string, queued: boolean) => ({ n, message: text, sent_at: ago(900 - n), turn_id: queued ? '' : 't', completed_at: null, success: null, queued });

function request(over: Partial<RequestItem> = {}): RequestItem {
	return {
		project_id: 'p-donk',
		project_slug: 'donk',
		project_name: 'donk',
		organization_slug: 'beta',
		session_id: 'c8',
		n: 2,
		sender: 'u-1',
		prompt: 'Then fix the tests',
		provider_id: 'pr-1',
		provider_name: 'Anthropic',
		model: 'claude-opus-5-5',
		state: 'queued',
		waiting: false,
		can_process_next: true,
		can_redirect: true,
		can_cancel: false,
		can_send_now: true,
		will_interrupt: false,
		position: 2,
		created_at: ago(800),
		...over
	};
}

let messages: ReturnType<typeof message>[];

async function mount() {
	render(ActivityPanel, { row, multiOrg: false, now: NOW, meID: 'u-1', canStop: true, fullView: false, onselect: vi.fn(), onclose: vi.fn() });
	for (let i = 0; i < 4; i++) await vi.advanceTimersByTimeAsync(0);
}

beforeEach(() => {
	setFallbackPollMs(1500);
	vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
	vi.setSystemTime(NOW);
	userDirectory.clear();
	vi.mocked(listUsers).mockReset().mockResolvedValue([]);
	messages = [message(1, 'Fix the zoom', false), message(2, 'Then fix the tests', true)];
	getMock.mockReset().mockImplementation(async () => ({ session: { id: 'c8', status: 'running', title: row.title }, messages, view: { roots: [], lost: false } }) as unknown as SessionDetail);
	vi.mocked(listSessionEvents).mockReset().mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	requestsMock.mockReset().mockResolvedValue({ requests: [request()], truncated: false });
	moveMock.mockReset().mockResolvedValue({} as never);
});

afterEach(() => {
	cleanup();
	setSharedListingFeed(tickFeed);
	setFallbackPollMs(2500);
	vi.useRealTimers();
});

const lineOf = (text: string) => [...document.querySelectorAll<HTMLElement>('.stream .entry')].find((e) => e.textContent?.includes(text));

describe('ActivityPanel queued messages (IMM-2784)', () => {
	it('marks the queued message as queued and leaves the sent one alone', async () => {
		await mount();
		expect(lineOf('Then fix the tests')?.getAttribute('data-turn')).toBe('queued');
		expect(lineOf('Fix the zoom')?.getAttribute('data-turn')).not.toBe('queued');
	});

	it('joins the session\'s request rows in, by its id, and gives only the queued line an ellipsis menu', async () => {
		await mount();
		expect(requestsMock).toHaveBeenCalledWith(undefined, { session_id: 'c8' });
		expect(lineOf('Then fix the tests')?.querySelector('[aria-haspopup="menu"]')).toBeTruthy();
		expect(lineOf('Fix the zoom')?.querySelector('[aria-haspopup="menu"]')).toBeNull();
	});

	it('puts the ellipsis ON the queued line, after its queued badge, not in a row under it', async () => {
		await mount();
		const line = lineOf('Then fix the tests')!.querySelector('.line')!;
		const btn = line.querySelector('[aria-haspopup="menu"]');
		expect(btn).toBeTruthy();
		expect(line.lastElementChild?.contains(btn)).toBe(true);
		expect(line.textContent).toContain('queued');
	});

	it('offers each action only where the server flag allows it', async () => {
		requestsMock.mockResolvedValue({ requests: [request({ can_send_now: false, can_redirect: false })], truncated: false });
		await mount();
		await fireEvent.click(screen.getByRole('button', { name: /Queue actions, request 2/ }));
		expect(screen.getAllByRole('menuitem').map((b) => b.textContent?.trim())).toEqual(['Process next']);
	});

	it('offers no menu when the caller has no row for the message (no Requests: Read)', async () => {
		requestsMock.mockRejectedValue(new Error('403'));
		await mount();
		expect(document.querySelector('[aria-haspopup="menu"]')).toBeNull();
	});

	it('does not read requests for a session with nothing queued', async () => {
		messages = [message(1, 'Fix the zoom', false)];
		await mount();
		expect(requestsMock).not.toHaveBeenCalled();
	});

	it('Process next calls the API for the message and reads the session and its requests again', async () => {
		await mount();
		const reads = requestsMock.mock.calls.length;
		await fireEvent.click(screen.getByRole('button', { name: /Queue actions, request 2/ }));
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process next/ }));
		for (let i = 0; i < 4; i++) await vi.advanceTimersByTimeAsync(0);
		expect(moveMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8', 2);
		expect(requestsMock.mock.calls.length).toBeGreaterThan(reads);
	});

	it('Cancel message asks first, then cancels the message and reads the session and its requests again (IMM-2786)', async () => {
		requestsMock.mockResolvedValue({ requests: [request({ can_cancel: true })], truncated: false });
		cancelMock.mockResolvedValue({} as never);
		await mount();
		const reads = requestsMock.mock.calls.length;
		await fireEvent.click(screen.getByRole('button', { name: /Queue actions, request 2/ }));
		await fireEvent.click(screen.getByRole('menuitem', { name: /Cancel message/ }));
		expect(cancelMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: /Cancel this message/ }));
		for (let i = 0; i < 4; i++) await vi.advanceTimersByTimeAsync(0);
		expect(cancelMock).toHaveBeenCalledWith(undefined, 'p-donk', 'c8', 2);
		expect(requestsMock.mock.calls.length).toBeGreaterThan(reads);
	});
});

describe('ActivityPanel queue edges (IMM-2784)', () => {
	it('shows no menu in a sub-agent view', async () => {
		render(ActivityPanel, { row: { ...row, sub_agents: [{ id: 's1', parent_id: 'root', name: 'Helper', model: 'm', state: 'running', waiting: false, detail: '', state_since: ago(5) }] } as never, agentID: 's1', multiOrg: false, now: NOW, meID: 'u-1', canStop: true, fullView: false, onselect: vi.fn(), onclose: vi.fn() });
		for (let i = 0; i < 4; i++) await vi.advanceTimersByTimeAsync(0);
		expect(document.querySelector('[aria-haspopup="menu"]')).toBeNull();
	});

	it('drops the rows once a poll shows nothing queued', async () => {
		await mount();
		expect(document.querySelector('[aria-haspopup="menu"]')).toBeTruthy();
		// The message is taken in; the next poll shows it unqueued while the stale row is still the server's answer.
		messages = [message(1, 'Fix the zoom', false), message(2, 'Then fix the tests', false)];
		await vi.advanceTimersByTimeAsync(3000);
		// A later poll that queues it again must not show the old row's flags before its own read.
		requestsMock.mockReset().mockImplementation(() => new Promise(() => {}));
		messages = [message(1, 'Fix the zoom', false), message(2, 'Then fix the tests', true)];
		await vi.advanceTimersByTimeAsync(3000);
		expect(document.querySelector('[aria-haspopup="menu"]')).toBeNull();
	});
});

describe('queued line style (IMM-2784)', () => {
	// happy-dom does not apply a component's stylesheet, so the rule is read from its source: grey text on a grey ground.
	it('paints a queued entry grey on grey from the palette tokens', async () => {
		const { readFileSync } = await import('node:fs');
		const css = readFileSync('src/lib/components/SessionStream.svelte', 'utf8');
		const rule = /\.entry\[data-turn='queued'\]\s*\{([^}]*)\}/.exec(css)?.[1] ?? '';
		expect(rule).toContain('background: var(--surface)');
		expect(rule).toContain('color: var(--ink-dim)');
	});
});
