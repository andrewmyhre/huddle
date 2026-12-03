import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionPage, listRequests, processNextRequest, type Session, type RequestItem } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listSessionPage: vi.fn(), listProjectProviders: vi.fn(), getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn(), processNextRequest: vi.fn() };
});

const getMock = vi.mocked(getSession);
const eventsMock = vi.mocked(listSessionEvents);
const listMock = vi.mocked(listSessionPage);
const reqMock = vi.mocked(listRequests);
const moveMock = vi.mocked(processNextRequest);

const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;

function ev(seq: number, kind: string, agent_event: object) {
	return { seq, kind, received_at: `2026-01-01T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event } };
}
const reply = (seq: number, text: string) => ev(seq, 'message', { message: { text } });
const done = (seq: number) => ev(seq, 'turn_completed', { turn_completed: { success: true } });

let scrollTop = 0;
const el = document.documentElement;
const scrollTo = vi.fn();

beforeEach(() => {
	vi.useFakeTimers();
	for (const m of [getMock, eventsMock, listMock, reqMock, moveMock]) m.mockReset();
	listMock.mockResolvedValue({ sessions: [] } as never);
	reqMock.mockResolvedValue({ requests: [], truncated: false });
	getMock.mockResolvedValue({ session: conv, messages: [], view: { roots: [] } } as never);
	scrollTop = 0;
	scrollTo.mockReset();
	Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => 1000 });
	Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => 100 });
	Object.defineProperty(el, 'scrollTop', { configurable: true, get: () => scrollTop, set: (v) => (scrollTop = v) });
	Object.defineProperty(document, 'scrollingElement', { configurable: true, get: () => el });
	window.scrollTo = ((o: ScrollToOptions) => {
		scrollTo(o);
		scrollTop = 900;
	}) as never;
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

async function open(first: object[]) {
	eventsMock.mockResolvedValueOnce({ events: first, next_after_seq: first.length } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(conv);
	await vi.advanceTimersByTimeAsync(0);
	const view = render(SessionThread, { ctrl, s: ctrl.session! });
	await vi.advanceTimersByTimeAsync(0);
	return { ctrl, view };
}

async function arrive(events: object[], total: number) {
	eventsMock.mockResolvedValueOnce({ events, next_after_seq: total } as never);
	await vi.advanceTimersByTimeAsync(1000);
}

const words = (n: number, tag = 'w') => Array.from({ length: n }, (_, i) => `${tag}${i}`).join(' ');
const prose = (container: HTMLElement, seq: number) => container.querySelector(`li[data-key="e${seq}"] .prose`) as HTMLElement | null;
const cursors = (c: HTMLElement) => c.querySelectorAll('.tw-cursor').length;
const stubMotion = (reduce: boolean) =>
	vi.stubGlobal('matchMedia', (q: string) => ({ matches: reduce && q.includes('reduced-motion'), media: q, addEventListener() {}, removeEventListener() {} }));

describe('a live reply types itself out (IMM-2863)', () => {
	beforeEach(() => stubMotion(false));
	afterEach(() => vi.unstubAllGlobals());

	it('types a reply that arrives live at the bottom, with a cursor, and leaves history whole', async () => {
		const { ctrl, view } = await open([reply(1, words(30, 'old'))]);
		expect(prose(view.container, 1)?.textContent).toBe(words(30, 'old'));
		expect(cursors(view.container)).toBe(0);
		await arrive([reply(2, words(100, 'new'))], 2);
		expect(cursors(view.container)).toBe(1);
		expect(prose(view.container, 2)?.textContent?.replace('\u2588', '')).not.toBe(words(100, 'new'));
		expect(prose(view.container, 1)?.textContent).toBe(words(30, 'old'));
		await vi.advanceTimersByTimeAsync(3200);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'new'));
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});

	it('never types what was on the page as the session finished loading', async () => {
		eventsMock.mockResolvedValueOnce({ events: [reply(1, words(100, 'old'))], next_after_seq: 1 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		const view = render(SessionThread, { ctrl, s: ctrl.session! });
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session?.loaded).toBe(true);
		expect(prose(view.container, 1)?.textContent).toBe(words(100, 'old'));
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});

	it('finishes at once on a click', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(100, 'new'))], 2);
		expect(cursors(view.container)).toBe(1);
		await fireEvent.click(document.body);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'new'));
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});

	it('finishes at once on a key press', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(100, 'new'))], 2);
		await fireEvent.keyDown(document.body, { key: 'a' });
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'new'));
		ctrl.destroy();
	});

	it('goes on typing when a tool row and the turn completing arrive after the reply', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(100, 'one'))], 2);
		expect(cursors(view.container)).toBe(1);
		await arrive([ev(3, 'tool_started', { tool_started: { tool_call_id: 'c', name: 'Read' } }), done(4)], 4);
		expect(cursors(view.container)).toBe(1);
		expect(prose(view.container, 2)?.textContent?.replace('\u2588', '')).not.toBe(words(100, 'one'));
		await vi.advanceTimersByTimeAsync(3200);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'one'));
		ctrl.destroy();
	});

	it('finishes the earlier reply when a newer reply arrives, and types that one', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(100, 'one'))], 2);
		await arrive([reply(3, words(100, 'two'))], 3);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'one'));
		expect(cursors(view.container)).toBe(1);
		expect(prose(view.container, 3)?.textContent?.includes('two99')).toBe(false);
		ctrl.destroy();
	});

	it('does not type a finished reply again when its row is built again', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(60, 'one'))], 2);
		await vi.advanceTimersByTimeAsync(3200);
		expect(cursors(view.container)).toBe(0);
		// The page builds the row again (a different thread filter and back).
		ctrl.display = { messages: false, thoughts: true, tool_uses: true, hooks: false } as never;
		await vi.advanceTimersByTimeAsync(0);
		ctrl.display = { messages: true, thoughts: true, tool_uses: true, hooks: false } as never;
		await vi.advanceTimersByTimeAsync(0);
		expect(cursors(view.container)).toBe(0);
		expect(prose(view.container, 2)?.textContent).toBe(words(60, 'one'));
		ctrl.destroy();
	});

	it('does not type when the reader has scrolled up', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		scrollTop = 100;
		await fireEvent.scroll(window);
		await arrive([reply(2, words(100, 'new'))], 2);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'new'));
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});

	it('finishes when the reader scrolls up while it types', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(100, 'new'))], 2);
		expect(cursors(view.container)).toBe(1);
		scrollTop = 100;
		await fireEvent.scroll(window);
		await vi.advanceTimersByTimeAsync(0);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'new'));
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});

	it('does not type when the reader asks for reduced motion', async () => {
		stubMotion(true);
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, words(100, 'new'))], 2);
		expect(prose(view.container, 2)?.textContent).toBe(words(100, 'new'));
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});

	it('shows a code block whole', async () => {
		const { ctrl, view } = await open([reply(1, 'Old.')]);
		await arrive([reply(2, '```\nls -la\n```')], 2);
		expect(prose(view.container, 2)?.querySelector('pre')?.textContent).toContain('ls -la');
		expect(cursors(view.container)).toBe(0);
		ctrl.destroy();
	});
});
