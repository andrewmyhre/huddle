import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionEventsBefore, listSessionPage, listRequests, getMySettings, ApiError, type Session, type DisplaySettings } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { HISTORY_AUTO_PAGES } from './sessionState';
import SessionThread from './SessionThread.svelte';

// IMM-2590: the medium findings of the history paging and stick-to-bottom review. Each test fails on the code before the fix.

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

const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
const other = { ...conv, id: 'c-2', title: 'Other' } as Session;

function ev(seq: number, kind: string, agent_event: object) {
	return { seq, kind, received_at: `2026-01-01T00:${String(seq).padStart(2, '0')}:00Z`, event: { agent_event } };
}
const reply = (seq: number, text = `reply ${seq}`) => ev(seq, 'message', { message: { text } });
const evs = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => reply(from + i));
const requested = (seq: number) => ev(seq, 'permission_requested', { agent_id: 'a', permission_requested: { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{}' } });
const resolved = (seq: number) => ev(seq, 'permission_resolved', { agent_id: 'a', permission_resolved: { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' } });
const started = (seq: number) => ev(seq, 'tool_started', { agent_id: 'a', tool_started: { tool_call_id: 'c1', name: 'Bash', input_summary: 'ls' } });
const finished = (seq: number) => ev(seq, 'tool_finished', { agent_id: 'a', tool_finished: { tool_call_id: 'c1', status: 'TOOL_STATUS_SUCCEEDED' } });

function detail(c: Session, lastSeq: number) {
	return { session: { ...c, last_seq: lastSeq }, messages: [], view: { roots: [] } } as never;
}

type Obs = { cb: (hits: { isIntersecting: boolean }[]) => void; target: Element | null; disconnected: boolean };
let observers: Obs[] = [];
let scrollTop = 0;
let height = 1000;
let autoFire = false;
const scrollTo = vi.fn();
const el = document.documentElement;

beforeEach(() => {
	vi.useFakeTimers();
	for (const m of [getMock, forwardMock, beforeMock, listMock, reqMock]) m.mockReset();
	listMock.mockResolvedValue({ sessions: [] } as never);
	reqMock.mockResolvedValue({ requests: [], truncated: false });
	// Unmocked, the settings read was a real fetch to localhost:3000 that failed with a 404 (IMM-2704). Several tests set
	// ctrl.display by hand, so the read must not answer with settings that would overwrite it: it fails, as it did.
	vi.mocked(getMySettings).mockRejectedValue(new ApiError(404, 'GET /api/v1/me/settings'));
	forwardMock.mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	observers = [];
	scrollTop = 0;
	height = 1000;
	autoFire = false;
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
				// A real observer reports a target that is in view as soon as it observes it.
				if (autoFire) queueMicrotask(() => !this.o.disconnected && this.o.cb([{ isIntersecting: true }]));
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

afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

const live = () => observers.filter((o) => !o.disconnected && o.target);

async function open(c: Session, lastSeq: number, newest: object[], hasOlder: boolean) {
	getMock.mockResolvedValue(detail(c, lastSeq));
	beforeMock.mockResolvedValueOnce({ events: newest, next_after_seq: lastSeq, has_more: false, has_older: hasOlder } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(c);
	await vi.advanceTimersByTimeAsync(0);
	return ctrl;
}

async function renderThread(ctrl: SessionController) {
	const r = render(SessionThread, { ctrl, s: ctrl.session! });
	await vi.advanceTimersByTimeAsync(0);
	return r;
}

describe('history paging keeps the reader\'s place (IMM-2590, #327)', () => {
	/** Lay the first entry out at document y `docY()`, so the anchor's own movement is measurable. */
	function layout(docY: () => number) {
		const rect = Element.prototype.getBoundingClientRect;
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			if (this.matches('li.entry')) {
				const at = this.getAttribute('data-key') === 'e31' ? docY() : docY() + 5000;
				return { top: at - scrollTop, height: 20 } as DOMRect;
			}
			return rect.call(this);
		});
	}

	it('adds only the growth above the reader to where the reader is now, not to where they were', async () => {
		const ctrl = await open(conv, 40, evs(31, 40), true);
		await renderThread(ctrl);
		let above = 0;
		layout(() => above);
		scrollTop = 40;
		let release!: (v: never) => void;
		beforeMock.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		// The reader keeps scrolling while the stretch loads.
		scrollTop = 300;
		scrollTo.mockClear();
		above = 600;
		height = 1600;
		release({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo).toHaveBeenCalledWith({ top: 900, behavior: 'instant' });
		ctrl.destroy();
	});

	it('does not count live growth below the reader as growth above them', async () => {
		const ctrl = await open(conv, 40, evs(31, 40), true);
		await renderThread(ctrl);
		let above = 0;
		layout(() => above);
		scrollTop = 40;
		let release!: (v: never) => void;
		beforeMock.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		scrollTo.mockClear();
		above = 600;
		// 600 above, and 200 more arrived at the bottom while the stretch loaded.
		height = 1800;
		release({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo).toHaveBeenCalledWith({ top: 640, behavior: 'instant' });
		ctrl.destroy();
	});

	it('leaves the scroll alone when another session was opened while the stretch loaded', async () => {
		const ctrl = await open(conv, 40, evs(31, 40), true);
		const view = await renderThread(ctrl);
		scrollTop = 40;
		let release!: (v: never) => void;
		beforeMock.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(0);
		// The reader opens another session; the thread starts it at its bottom.
		getMock.mockResolvedValue(detail(other, 5));
		beforeMock.mockResolvedValueOnce({ events: evs(1, 5), next_after_seq: 5, has_more: false, has_older: false } as never);
		ctrl.openSession(other);
		await vi.advanceTimersByTimeAsync(0);
		await view.rerender({ ctrl, s: ctrl.session! });
		await vi.advanceTimersByTimeAsync(0);
		scrollTo.mockClear();
		height = 1600;
		release({ events: evs(21, 30), next_after_seq: 30, has_older: true } as never);
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo.mock.calls.filter(([o]) => o.behavior === 'instant')).toEqual([]);
		ctrl.destroy();
	});
});

describe('a filter that hides what loads does not pull the whole history (IMM-2590, #327)', () => {
	const hideAll: DisplaySettings = { messages: false, thoughts: false, tool_uses: false, hooks: false } as DisplaySettings;

	it('reads on through stretches that show nothing, up to a cap, then waits for the reader (IMM-2830)', async () => {
		autoFire = true;
		const ctrl = await open(conv, 400, evs(391, 400), true);
		ctrl.display = hideAll;
		// Every older stretch is ten events the reader's filters hide, down to seq 1.
		beforeMock.mockImplementation((async (_c: unknown, _p: unknown, _s: unknown, before: number) => {
			const from = Math.max(1, before - 10);
			return { events: evs(from, before - 1), next_after_seq: 400, has_older: from > 1 };
		}) as never);
		await renderThread(ctrl);
		await vi.advanceTimersByTimeAsync(50);
		// The newest stretch plus HISTORY_AUTO_PAGES that showed nothing: not the whole history (39 stretches).
		expect(beforeMock).toHaveBeenCalledTimes(1 + HISTORY_AUTO_PAGES);
		const more = screen.getByRole('button', { name: 'Load earlier history' });
		await fireEvent.click(more);
		await vi.advanceTimersByTimeAsync(0);
		// The reader's ask reads on to the start: 39 stretches in all, 19 more.
		expect(beforeMock).toHaveBeenCalledTimes(1 + 39);
		expect(screen.queryByRole('button', { name: 'Load earlier history' })).toBeNull();
		ctrl.destroy();
	});

	it('opens on a message that lies behind stretches of only hidden kinds, with the default filters (IMM-2830)', async () => {
		// The newest stretch is a turn's bookkeeping: state changes, usage and turn markers, none of which a thread shows.
		const quiet = (from: number, to: number) =>
			Array.from({ length: to - from + 1 }, (_, i) => {
				const seq = from + i;
				return seq % 3 === 0
					? ev(seq, 'usage', { usage: { input_tokens: 1 } })
					: seq % 3 === 1
						? ev(seq, 'state_changed', { state_changed: { state: 'AGENT_STATE_IDLE' } })
						: ev(seq, 'turn_started', { turn_started: { turn_id: `t${seq}` } });
			});
		const ctrl = await open(conv, 40, quiet(31, 40), true);
		beforeMock.mockResolvedValueOnce({ events: quiet(21, 30), next_after_seq: 40, has_older: true } as never);
		beforeMock.mockResolvedValueOnce({ events: [reply(15, 'the last words'), ...quiet(16, 20)], next_after_seq: 40, has_older: true } as never);
		// What a loop that did not stop at the message would read next.
		beforeMock.mockResolvedValueOnce({ events: quiet(6, 14), next_after_seq: 40, has_older: true } as never);
		await renderThread(ctrl);
		live().at(-1)!.cb([{ isIntersecting: true }]);
		await vi.advanceTimersByTimeAsync(50);
		// Both quiet stretches were read in one go and the message behind them is on the page.
		expect(beforeMock).toHaveBeenCalledTimes(3);
		expect(screen.getByText('the last words')).toBeTruthy();
		ctrl.destroy();
	});

	it('keeps chaining while each stretch shows something', async () => {
		autoFire = true;
		const ctrl = await open(conv, 40, evs(31, 40), true);
		for (let from = 21; from >= 1; from -= 10) {
			beforeMock.mockResolvedValueOnce({ events: evs(from, from + 9), next_after_seq: 40, has_older: from > 1 } as never);
		}
		await renderThread(ctrl);
		await vi.advanceTimersByTimeAsync(50);
		expect(beforeMock).toHaveBeenCalledTimes(4);
		expect(screen.queryByRole('button', { name: 'Load earlier history' })).toBeNull();
		ctrl.destroy();
	});
});

describe('Tool uses off hides tool calls and does not stall the history paging wrongly (IMM-2592, #333)', () => {
	const noTools = { messages: true, thoughts: true, tool_uses: false, hooks: true } as DisplaySettings;
	// One settled call per three sequence numbers: request, start, decision, result is four rows, so use 4 per call.
	const call = (from: number, id: string) => [
		ev(from, 'permission_requested', { agent_id: 'a', permission_requested: { request_id: `r${id}`, tool_call_id: `c${id}`, tool_name: 'Bash', input_json: '{}' } }),
		ev(from + 1, 'tool_started', { agent_id: 'a', tool_started: { tool_call_id: `c${id}`, name: 'Bash', input_summary: 'ls' } }),
		ev(from + 2, 'permission_resolved', { agent_id: 'a', permission_resolved: { request_id: `r${id}`, outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' } }),
		ev(from + 3, 'tool_finished', { agent_id: 'a', tool_finished: { tool_call_id: `c${id}`, status: 'TOOL_STATUS_SUCCEEDED' } })
	];

	it('reads on through stretches that are only hidden tool calls, up to a cap, then loads more on request', async () => {
		autoFire = true;
		const ctrl = await open(conv, 400, evs(393, 400), true);
		ctrl.display = noTools;
		// Each older stretch is two settled calls (eight events), all hidden, down to seq 1.
		beforeMock.mockImplementation((async (_c: unknown, _p: unknown, _s: unknown, before: number) => {
			const from = Math.max(1, before - 8);
			return { events: [...call(from, `${from}a`), ...call(from + 4, `${from}b`)].filter((e) => e.seq < before), next_after_seq: 400, has_older: from > 1 };
		}) as never);
		await renderThread(ctrl);
		await vi.advanceTimersByTimeAsync(50);
		expect(beforeMock).toHaveBeenCalledTimes(1 + HISTORY_AUTO_PAGES);
		expect(document.querySelectorAll('li[data-kind="permission_requested"], li[data-kind="tool_call"]').length).toBe(0);
		expect(screen.getByRole('button', { name: 'Load earlier history' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Load earlier history' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(beforeMock.mock.calls.length).toBeGreaterThan(1 + HISTORY_AUTO_PAGES);
		ctrl.destroy();
	});

	it('keeps loading while each stretch still shows a reply beside its hidden calls', async () => {
		autoFire = true;
		const ctrl = await open(conv, 40, evs(31, 40), true);
		ctrl.display = noTools;
		for (let from = 21; from >= 1; from -= 10) {
			beforeMock.mockResolvedValueOnce({ events: [reply(from), ...call(from + 1, `${from}`)], next_after_seq: 40, has_older: from > 1 } as never);
		}
		await renderThread(ctrl);
		await vi.advanceTimersByTimeAsync(50);
		expect(beforeMock).toHaveBeenCalledTimes(4);
		expect(screen.queryByRole('button', { name: 'Load earlier history' })).toBeNull();
		ctrl.destroy();
	});

	it('hides a settled prompt but shows one the live view still holds', async () => {
		const held = { request_id: 'rh', tool_call_id: 'ch', tool_name: 'Bash', input_json: '{}' };
		getMock.mockResolvedValue({ ...(detail(conv, 40) as object), view: { roots: [{ id: 'a', state: 'AGENT_STATE_WORKING', terminal: false, children: [], permission_requests: [held], question_requests: [] }] } } as never);
		beforeMock.mockResolvedValueOnce({
			events: [...call(31, 'old'), ev(36, 'permission_requested', { agent_id: 'a', permission_requested: held })],
			next_after_seq: 40,
			has_more: false,
			has_older: false
		} as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.display = noTools;
		await renderThread(ctrl);
		const rows = [...document.querySelectorAll('li.entry')].map((l) => l.getAttribute('data-kind'));
		// The settled call is one summary line; the held prompt shows whole (IMM-2864).
		expect(rows).toEqual(['tool_summary', 'permission_requested']);
		ctrl.destroy();
	});
});

describe('folding a call does not hide arrivals from the thread (IMM-2590, #316)', () => {
	async function openRunning(first: object[]) {
		getMock.mockResolvedValue(detail(conv, 0));
		forwardMock.mockResolvedValueOnce({ events: first, next_after_seq: first.length } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		await renderThread(ctrl);
		return ctrl;
	}
	// Running tool: three raw rows. Its result and a reply arrive: the call folds into one row, so 3 rows become 2.
	const before = () => [requested(1), resolved(2), started(3)];
	async function poll(ctrl: SessionController) {
		forwardMock.mockResolvedValueOnce({ events: [finished(4), reply(5, 'All done.')], next_after_seq: 5 } as never);
		await vi.advanceTimersByTimeAsync(1000);
		return ctrl;
	}

	it('follows a pinned reader when a poll folds a call and brings a reply', async () => {
		const ctrl = await openRunning(before());
		scrollTo.mockClear();
		await poll(ctrl);
		expect(document.querySelectorAll('li.entry').length).toBe(2);
		expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
		ctrl.destroy();
	});

	it('counts the arrival as unseen for a reader who scrolled up', async () => {
		const ctrl = await openRunning(before());
		scrollTop = 100;
		await fireEvent.scroll(window);
		scrollTo.mockClear();
		await poll(ctrl);
		expect(scrollTo).not.toHaveBeenCalled();
		expect(screen.getByRole('button', { name: /Jump to latest \(\d+ new\)/ })).toBeTruthy();
		ctrl.destroy();
	});
});

describe('the sticky comms area growing does not cover the newest entry (IMM-2590, #319/#321)', () => {
	async function withFollowHeight() {
		const fire: (() => void)[] = [];
		vi.stubGlobal(
			'ResizeObserver',
			class {
				constructor(private cb: () => void) {}
				observe() {
					fire.push(this.cb);
				}
				disconnect() {}
			}
		);
		let followH = 120;
		const rect = Element.prototype.getBoundingClientRect;
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			return this.classList.contains('follow') ? ({ height: followH } as DOMRect) : rect.call(this);
		});
		getMock.mockResolvedValue(detail(conv, 1));
		forwardMock.mockResolvedValueOnce({ events: [reply(1)], next_after_seq: 1 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		await renderThread(ctrl);
		const grow = async (h: number) => {
			followH = h;
			for (const f of fire) f();
			await vi.advanceTimersByTimeAsync(0);
		};
		return { ctrl, grow };
	}

	it('scrolls to the bottom when the area grows under a reader who is at the bottom', async () => {
		const { ctrl, grow } = await withFollowHeight();
		scrollTo.mockClear();
		await grow(190);
		expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
		ctrl.destroy();
	});

	it('leaves a reader who scrolled up alone, and does nothing when the area shrinks', async () => {
		const { ctrl, grow } = await withFollowHeight();
		scrollTo.mockClear();
		await grow(80);
		expect(scrollTo).not.toHaveBeenCalled();
		scrollTop = 100;
		await fireEvent.scroll(window);
		scrollTo.mockClear();
		await grow(190);
		expect(scrollTo).not.toHaveBeenCalled();
		ctrl.destroy();
	});
});
