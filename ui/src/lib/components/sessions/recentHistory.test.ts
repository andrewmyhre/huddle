import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionEventsBefore, listSessionPage, listRequests, getMySettings, ApiError, type Session } from '$lib/api';
import { HISTORY_STRETCH_CAP, HISTORY_WINDOW_SECONDS, newConv, shownMessages } from './sessionState';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';
import { keepPlace, prependedCount, StickToBottom, type Scroller } from './stickToBottom.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionEventsBefore: vi.fn(),
		listRequests: vi.fn(),
		getMySettings: vi.fn()
	};
});

const getMock = vi.mocked(getSession);
const forwardMock = vi.mocked(listSessionEvents);
const beforeMock = vi.mocked(listSessionEventsBefore);
const listMock = vi.mocked(listSessionPage);
const reqMock = vi.mocked(listRequests);

const conv = { id: 'c-1', title: 'T', status: 'idle', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;

function ev(seq: number, text = `reply ${seq}`) {
	return { seq, kind: 'message', received_at: `2026-01-01T00:${String(seq).padStart(2, '0')}:00Z`, event: { agent_event: { message: { text } } } };
}
const evs = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => ev(from + i));

function detail(lastSeq: number | undefined, messages: object[] = []) {
	return { session: { ...conv, ...(lastSeq === undefined ? {} : { last_seq: lastSeq }) }, messages, view: null } as never;
}

beforeEach(() => {
	vi.useFakeTimers();
	for (const m of [getMock, forwardMock, beforeMock, listMock, reqMock]) m.mockReset();
	listMock.mockResolvedValue({ sessions: [] } as never);
	reqMock.mockResolvedValue({ requests: [], truncated: false });
	// Unmocked, the thread's settings read was a real fetch to localhost:3000 (IMM-2704).
	vi.mocked(getMySettings).mockResolvedValue({ display: { messages: true, thoughts: true, tool_uses: true, hooks: true }, updated_at: null } as never);
	forwardMock.mockResolvedValue({ events: [], next_after_seq: 0 } as never);
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.unstubAllGlobals();
});

async function open(lastSeq: number | undefined, newest: object[], hasOlder: boolean, messages: object[] = []) {
	getMock.mockResolvedValue(detail(lastSeq, messages));
	beforeMock.mockResolvedValueOnce({ events: newest, next_after_seq: lastSeq ?? 0, has_more: false, has_older: hasOlder } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(conv);
	await vi.advanceTimersByTimeAsync(0);
	return ctrl;
}

describe('opening on the newest stretch (IMM-2585)', () => {
	it('reads one stretch back from the newest event, then follows forward from last_seq', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		expect(beforeMock).toHaveBeenCalledTimes(1);
		expect(beforeMock).toHaveBeenCalledWith(undefined, 'p', 'c-1', 41, HISTORY_WINDOW_SECONDS, HISTORY_STRETCH_CAP);
		expect(HISTORY_WINDOW_SECONDS).toBe(7200);
		expect(HISTORY_STRETCH_CAP).toBe(1000);
		const s = ctrl.session!;
		expect(s.events.map((e) => e.seq)).toEqual([31, 32, 33, 34, 35, 36, 37, 38, 39, 40]);
		expect(s.hasOlder).toBe(true);
		expect(s.windowStart).toBe(31);
		expect(s.historyLoaded).toBe(true);
		// The forward read starts after the newest, never at 0.
		expect(forwardMock).toHaveBeenCalledWith(undefined, 'p', 'c-1', 40, 500);
		expect(forwardMock).not.toHaveBeenCalledWith(undefined, 'p', 'c-1', 0, 500);
		ctrl.destroy();
	});

	it('reads the stretch once, not on every poll', async () => {
		getMock.mockResolvedValue({ session: { ...conv, status: 'running', last_seq: 40 }, messages: [], view: { roots: [] } } as never);
		beforeMock.mockResolvedValueOnce({ events: evs(31, 40), next_after_seq: 40, has_older: true } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(3000);
		// A live session is polled every second: the stretch is not read again.
		expect(getMock.mock.calls.length).toBeGreaterThan(2);
		expect(beforeMock).toHaveBeenCalledTimes(1);
		ctrl.destroy();
	});

	it('a session with no events reads no stretch and has nothing older', async () => {
		getMock.mockResolvedValue(detail(0));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		expect(beforeMock).not.toHaveBeenCalled();
		expect(ctrl.session!.hasOlder).toBe(false);
		expect(ctrl.session!.historyLoaded).toBe(true);
		ctrl.destroy();
	});

	it('a server that reports no last_seq is paged from the start as before', async () => {
		getMock.mockResolvedValue(detail(undefined));
		forwardMock.mockResolvedValueOnce({ events: evs(1, 3), next_after_seq: 3 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		expect(beforeMock).not.toHaveBeenCalled();
		expect(forwardMock).toHaveBeenCalledWith(undefined, 'p', 'c-1', 0, 500);
		expect(ctrl.session!.events).toHaveLength(3);
		expect(ctrl.session!.hasOlder).toBe(false);
		ctrl.destroy();
	});

	it('a failed stretch read is retried on the next poll and shows the error meanwhile', async () => {
		getMock.mockResolvedValue(detail(40));
		beforeMock.mockRejectedValueOnce(new Error('down')).mockResolvedValueOnce({ events: evs(35, 40), next_after_seq: 40, has_older: false } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session!.error).not.toBeNull();
		expect(ctrl.session!.historyLoaded).toBe(false);
		expect(ctrl.session!.events).toHaveLength(0);
		// A failed read leaves the session polling (it is not live here, so it asks again by a re-open).
		ctrl.destroy();
		const again = new SessionController('p');
		again.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		expect(again.session!.events.map((e) => e.seq)).toEqual([35, 36, 37, 38, 39, 40]);
		again.destroy();
	});
});

describe('loading older stretches (IMM-2585)', () => {
	it('prepends the stretch before the oldest held and says when nothing is older', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		beforeMock.mockResolvedValueOnce({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		await ctrl.loadOlder();
		expect(beforeMock).toHaveBeenLastCalledWith(undefined, 'p', 'c-1', 31, HISTORY_WINDOW_SECONDS, HISTORY_STRETCH_CAP);
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual(Array.from({ length: 20 }, (_, i) => 21 + i));
		expect(ctrl.session!.hasOlder).toBe(true);
		// The opening stretch stays the live one.
		expect(ctrl.session!.windowStart).toBe(31);
		beforeMock.mockResolvedValueOnce({ events: evs(1, 20), next_after_seq: 20, has_older: false } as never);
		await ctrl.loadOlder();
		expect(ctrl.session!.events[0].seq).toBe(1);
		expect(ctrl.session!.events).toHaveLength(40);
		expect(ctrl.session!.hasOlder).toBe(false);
		// Done: no further call.
		await ctrl.loadOlder();
		expect(beforeMock).toHaveBeenCalledTimes(3);
		ctrl.destroy();
	});

	it('takes only events before the oldest held, so an overlap never doubles a row', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		beforeMock.mockResolvedValueOnce({ events: evs(28, 33), next_after_seq: 33, has_older: true } as never);
		await ctrl.loadOlder();
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual([28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40]);
		ctrl.destroy();
	});

	it('an empty stretch ends the history even if the server said more', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		beforeMock.mockResolvedValueOnce({ events: [], next_after_seq: 0, has_older: true } as never);
		await ctrl.loadOlder();
		expect(ctrl.session!.hasOlder).toBe(false);
		ctrl.destroy();
	});

	it('does not start a second read while one is in flight, nor when nothing is older', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		let release!: (v: never) => void;
		beforeMock.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		const first = ctrl.loadOlder();
		expect(ctrl.session!.loadingOlder).toBe(true);
		await ctrl.loadOlder();
		expect(beforeMock).toHaveBeenCalledTimes(2);
		release({ events: evs(21, 30), next_after_seq: 30, has_older: false } as never);
		await first;
		expect(ctrl.session!.loadingOlder).toBe(false);
		await ctrl.loadOlder();
		expect(beforeMock).toHaveBeenCalledTimes(2);
		ctrl.destroy();
	});

	it('reads nothing before the first read has settled', async () => {
		const ctrl = new SessionController('p');
		const s = newConv(conv);
		s.events.push(ev(31) as never);
		s.hasOlder = true;
		ctrl.session = s;
		await ctrl.loadOlder();
		expect(beforeMock).not.toHaveBeenCalled();
		expect(s.loadingOlder).toBe(false);
	});

	it('keeps what is shown on a failure, reports it, and retries', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		beforeMock.mockRejectedValueOnce(new ApiError(500, 'GET', { title: 'boom' } as never));
		await ctrl.loadOlder();
		expect(ctrl.session!.olderError).not.toBeNull();
		expect(ctrl.session!.events).toHaveLength(10);
		expect(ctrl.session!.hasOlder).toBe(true);
		expect(ctrl.session!.loadingOlder).toBe(false);
		beforeMock.mockResolvedValueOnce({ events: evs(21, 30), next_after_seq: 30, has_older: false } as never);
		await ctrl.loadOlder();
		expect(ctrl.session!.olderError).toBeNull();
		expect(ctrl.session!.events).toHaveLength(20);
		ctrl.destroy();
	});

	it('drops the answer for a session that was closed meanwhile', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		const s = ctrl.session!;
		let release!: (v: never) => void;
		beforeMock.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		const pending = ctrl.loadOlder();
		ctrl.closeSession();
		release({ events: evs(21, 30), next_after_seq: 30, has_older: false } as never);
		await pending;
		expect(s.events).toHaveLength(10);
		expect(ctrl.session).toBeNull();
		ctrl.destroy();
	});
});

describe('derived state with partial history (IMM-2585)', () => {
	const msg = (n: number, at: string, extra: object = {}) => ({ n, message: `m${n}`, sent_at: at, consumed_at: at, completed_at: at, queued: false, ...extra }) as never;

	it('holds back messages older than the oldest event while older events exist', () => {
		const events = evs(31, 40);
		const old = msg(1, '2026-01-01T00:05:00Z');
		const edge = msg(2, '2026-01-01T00:31:00Z');
		const recent = msg(3, '2026-01-01T00:39:00Z');
		expect(shownMessages([old, edge, recent], events, true).map((m) => m.n)).toEqual([2, 3]);
		expect(shownMessages([old, edge, recent], events, false).map((m) => m.n)).toEqual([1, 2, 3]);
		expect(shownMessages([old, edge, recent], [], true)).toHaveLength(3);
	});

	it('places a message by when the agent took it in, not when it was sent', () => {
		const events = evs(31, 40);
		const late = msg(1, '2026-01-01T00:01:00Z', { consumed_at: '2026-01-01T00:35:00Z' });
		expect(shownMessages([late], events, true).map((m) => m.n)).toEqual([1]);
	});

	it('always shows a queued or running message, however old', () => {
		const events = evs(31, 40);
		const queued = msg(1, '2026-01-01T00:01:00Z', { queued: true, consumed_at: null });
		const running = msg(2, '2026-01-01T00:02:00Z', { completed_at: null });
		const done = msg(3, '2026-01-01T00:03:00Z');
		expect(shownMessages([queued, running, done], events, true).map((m) => m.n)).toEqual([1, 2]);
	});

	it('takes the pending prompts and agents from the live view, not from replay', async () => {
		// The permission_requested event is older than the stretch; the server's view still holds it.
		const view = { roots: [{ name: 'Kit', state: 'AGENT_STATE_AWAITING_PERMISSION', permission_requests: [{ request_id: 'r1' }], children: [] }] };
		getMock.mockResolvedValue({ session: { ...conv, last_seq: 40 }, messages: [], view } as never);
		beforeMock.mockResolvedValueOnce({ events: evs(31, 40), next_after_seq: 40, has_older: true } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		const { heldPermissions } = await import('$lib/agentEvent');
		expect([...heldPermissions(ctrl.session!.view).keys()]).toEqual(['r1']);
		ctrl.destroy();
	});
});

describe('keeping the reader\'s place (IMM-2585)', () => {
	it('keepPlace adds what the content grew by, never less than the old top', () => {
		expect(keepPlace(0, 1000, 1600)).toBe(600);
		expect(keepPlace(250, 1000, 1600)).toBe(850);
		expect(keepPlace(250, 1000, 900)).toBe(250);
	});

	it('prependedCount is how many entries are now before the old first one', () => {
		const e = (...keys: string[]) => keys.map((key) => ({ key }));
		expect(prependedCount('e5', e('e1', 'e2', 'e5', 'e6'))).toBe(2);
		expect(prependedCount('e5', e('e5', 'e6'))).toBe(0);
		expect(prependedCount('e5', e('e6', 'e7'))).toBe(0);
		expect(prependedCount(undefined, e('e1'))).toBe(0);
	});

	it('older entries put at the top do not add to the unseen count, new ones still do', () => {
		const scroller: Scroller = { metrics: () => ({ top: 0, client: 100, height: 1000 }), scrollToBottom: vi.fn(), reducedMotion: () => true };
		const stick = new StickToBottom(scroller);
		stick.reset(10);
		stick.pinned = false;
		stick.entries(25, 15);
		expect(stick.unseen).toBe(0);
		stick.entries(27, 0);
		expect(stick.unseen).toBe(2);
		expect(scroller.scrollToBottom).toHaveBeenCalledTimes(1);
	});
});

describe('the thread loads older history on scroll (IMM-2585)', () => {
	type Obs = { cb: (hits: { isIntersecting: boolean }[]) => void; target: Element | null; disconnected: boolean };
	let observers: Obs[] = [];
	let scrollTop = 0;
	let height = 1000;
	const scrollTo = vi.fn();
	const el = document.documentElement;

	beforeEach(() => {
		observers = [];
		scrollTop = 0;
		height = 1000;
		scrollTo.mockReset();
		vi.stubGlobal(
			'IntersectionObserver',
			class {
				o: Obs;
				constructor(cb: Obs['cb']) {
					this.o = { cb, target: null, disconnected: false };
					observers.push(this.o);
				}
				observe(t: Element) {
					this.o.target = t;
				}
				unobserve() {}
				disconnect() {
					this.o.disconnected = true;
				}
			}
		);
		Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => height });
		Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => 100 });
		Object.defineProperty(el, 'scrollTop', { configurable: true, get: () => scrollTop, set: (v) => (scrollTop = v) });
		Object.defineProperty(document, 'scrollingElement', { configurable: true, get: () => el });
		window.scrollTo = ((o: ScrollToOptions) => {
			scrollTo(o);
			if (typeof o.top === 'number') scrollTop = o.top;
		}) as never;
	});

	const live = () => observers.filter((o) => !o.disconnected && o.target);
	async function renderThread(ctrl: SessionController) {
		render(SessionThread, { ctrl, s: ctrl.session! });
		await vi.advanceTimersByTimeAsync(0);
	}
	const keys = () => [...document.querySelectorAll('li.entry')].map((li) => li.getAttribute('data-key'));

	it('shows a sentinel, loads the previous stretch when it is reached, and keeps the reader where they were', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		await renderThread(ctrl);
		expect(screen.getByTestId('older-sentinel')).toBeTruthy();
		expect(screen.queryByTestId('session-beginning')).toBeNull();
		scrollTop = 40;
		scrollTo.mockClear();
		// The thread anchors on its first entry (IMM-2590): lay it out so that it moves down with the height gained above it.
		const rect = vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			return { top: (this.matches('li.entry') ? height - 1000 : 0) - scrollTop } as DOMRect;
		});
		let release!: (v: never) => void;
		beforeMock.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByText('Loading earlier history…')).toBeTruthy();
		height = 1600;
		release({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		await vi.advanceTimersByTimeAsync(0);
		expect(keys().slice(0, 2)).toEqual(['e21', 'e22']);
		expect(scrollTo).toHaveBeenCalledWith({ top: 640, behavior: 'instant' });
		expect(screen.queryByRole('button', { name: /Jump to latest/ })).toBeNull();
		rect.mockRestore();
		ctrl.destroy();
	});

	it('observes nothing until the thread is at its bottom, and nothing while a stretch failed', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		render(SessionThread, { ctrl, s: ctrl.session! });
		expect(live()).toHaveLength(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(live().length).toBeGreaterThan(0);
		beforeMock.mockRejectedValueOnce(new Error('down'));
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session!.olderError).not.toBeNull();
		expect(live()).toHaveLength(0);
		ctrl.destroy();
	});

	it('shows the marker only once both the first read and the newest stretch have settled', async () => {
		const ctrl = new SessionController('p');
		for (const [loaded, historyLoaded] of [[false, true], [true, false], [false, false]]) {
			const s = newConv(conv);
			s.loaded = loaded;
			s.historyLoaded = historyLoaded;
			const { unmount } = render(SessionThread, { ctrl, s });
			await vi.advanceTimersByTimeAsync(0);
			expect(screen.queryByTestId('session-beginning'), `loaded ${loaded} historyLoaded ${historyLoaded}`).toBeNull();
			unmount();
		}
		const s = newConv(conv);
		s.loaded = true;
		s.historyLoaded = true;
		render(SessionThread, { ctrl, s });
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByTestId('session-beginning')).toBeTruthy();
	});

	it('holds back the messages older than the oldest loaded event, until nothing is older', async () => {
		const old = { n: 1, message: 'long ago', sent_at: '2026-01-01T00:01:00Z', consumed_at: '2026-01-01T00:01:00Z', completed_at: '2026-01-01T00:02:00Z', queued: false };
		const ctrl = await open(40, evs(31, 40), true, [old]);
		await renderThread(ctrl);
		expect(document.querySelector('[data-key="m1"]')).toBeNull();
		beforeMock.mockResolvedValueOnce({ events: evs(1, 30), next_after_seq: 30, has_older: false } as never);
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(document.querySelector('[data-key="m1"]')).not.toBeNull();
		ctrl.destroy();
	});

	it('does not load while the sentinel is not intersecting', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		await renderThread(ctrl);
		live().at(-1)!.cb([{ isIntersecting: false }]);
		await vi.advanceTimersByTimeAsync(0);
		expect(beforeMock).toHaveBeenCalledTimes(1);
		ctrl.destroy();
	});

	it('shows Beginning of session once nothing is older, and no sentinel', async () => {
		const ctrl = await open(40, evs(31, 40), false);
		await renderThread(ctrl);
		expect(screen.getByTestId('session-beginning').textContent).toBe('Beginning of session');
		expect(screen.queryByTestId('older-sentinel')).toBeNull();
		ctrl.destroy();
	});

	it('shows the marker after the last older stretch arrives', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		await renderThread(ctrl);
		beforeMock.mockResolvedValueOnce({ events: evs(21, 30), next_after_seq: 30, has_older: false } as never);
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByTestId('session-beginning')).toBeTruthy();
		expect(screen.queryByTestId('older-sentinel')).toBeNull();
		ctrl.destroy();
	});

	it('offers a retry when a stretch fails, and the retry loads it', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		await renderThread(ctrl);
		beforeMock.mockRejectedValueOnce(new Error('down'));
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		const retry = screen.getByRole('button', { name: 'Retry' });
		beforeMock.mockResolvedValueOnce({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		await fireEvent.click(retry);
		await vi.advanceTimersByTimeAsync(0);
		expect(keys()[0]).toBe('e21');
		ctrl.destroy();
	});

	it('does not read out older replies, and does not count them as new', async () => {
		const ctrl = await open(40, evs(31, 40), true);
		await renderThread(ctrl);
		beforeMock.mockResolvedValueOnce({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		scrollTop = 40;
		await fireEvent.scroll(window);
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(keys()[0]).toBe('e21');
		expect(screen.getByTestId('thread-live').textContent).toBe('');
		expect(screen.queryByRole('button', { name: /Jump to latest/ })).toBeNull();
		ctrl.destroy();
	});
});

it('newConv starts with no history read', () => {
	const s = newConv(conv);
	expect([s.historyLoaded, s.hasOlder, s.loadingOlder, s.olderError, s.windowStart]).toEqual([false, false, false, null, 0]);
});
