import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionPage, listRequests, processNextRequest, type Session, type RequestItem } from '$lib/api';
import { EVENTS_PAGE, newConv } from './sessionState';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';

// A full page of 500 entries takes 1-2.5s to render alone, and a CI runner under load pushes that past
// the 5s test limit. The paging logic is the same at any page size, so the test pages through 20 at a time.
vi.mock('./sessionState', async (importOriginal) => {
	const original = await importOriginal<typeof import('./sessionState')>();
	return { ...original, EVENTS_PAGE: 20 };
});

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
	render(SessionThread, { ctrl, s: ctrl.session! });
	await vi.advanceTimersByTimeAsync(0);
	return ctrl;
}

async function arrive(ctrl: SessionController, events: object[], total: number) {
	eventsMock.mockResolvedValueOnce({ events, next_after_seq: total } as never);
	await vi.advanceTimersByTimeAsync(1000);
}

const live = () => screen.getByTestId('thread-live').textContent;

describe('the thread follows its stream (IMM-2402)', () => {
	it('opens at the bottom and says nothing about what is already there', async () => {
		const ctrl = await open([reply(1, 'Old reply.')]);
		expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
		expect(live()).toBe('');
		ctrl.destroy();
	});

	it('follows a new entry while at the bottom, announces it, and shows no jump button', async () => {
		const ctrl = await open([reply(1, 'Old reply.')]);
		scrollTo.mockClear();
		await arrive(ctrl, [reply(2, 'Fresh news. And more.')], 2);
		expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
		expect(live()).toBe('Reply from Kit: Fresh news.');
		expect(screen.queryByRole('button', { name: /Jump to latest/ })).toBeNull();
		ctrl.destroy();
	});

	it('leaves a reader who scrolled up where they are and offers a jump button with a count', async () => {
		const ctrl = await open([reply(1, 'Old reply.')]);
		scrollTop = 100;
		await fireEvent.scroll(window);
		scrollTo.mockClear();
		await arrive(ctrl, [reply(2, 'One.'), reply(3, 'Two.')], 3);
		expect(scrollTo).not.toHaveBeenCalled();
		const btn = screen.getByRole('button', { name: 'Jump to latest (2 new)' });
		await fireEvent.click(btn);
		expect(scrollTo).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.queryByRole('button', { name: /Jump to latest/ })).toBeNull();
		ctrl.destroy();
	});

	it('floats the jump button just above the follow-up area, by its measured height, and follows it (IMM-2491 review)', async () => {
		// A ResizeObserver the test can fire, and a follow-up area whose height the test sets.
		// Only an observer that was asked to observe something fires.
		const observers: (() => void)[] = [];
		vi.stubGlobal(
			'ResizeObserver',
			class {
				constructor(private cb: () => void) {}
				observe() {
					observers.push(this.cb);
				}
				disconnect() {}
			}
		);
		let followH = 180;
		const rect = Element.prototype.getBoundingClientRect;
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			return this.classList.contains('follow') ? ({ height: followH } as DOMRect) : rect.call(this);
		});
		try {
			const ctrl = await open([reply(1, 'Old reply.')]);
			scrollTop = 100;
			await fireEvent.scroll(window);
			await arrive(ctrl, [reply(2, 'One.')], 2);
			const btn = () => screen.getByRole('button', { name: /Jump to latest/ });
			expect(btn().style.bottom).toBe('calc(180px + var(--space-s, 0.5rem))');
			// An error line (or Cancel) makes the area taller: the button moves up with it.
			followH = 236;
			for (const fire of observers) fire();
			await vi.advanceTimersByTimeAsync(0);
			expect(btn().style.bottom).toBe('calc(236px + var(--space-s, 0.5rem))');
			ctrl.destroy();
		} finally {
			vi.unstubAllGlobals();
			vi.restoreAllMocks();
		}
	});

	it('follows an entry that grows in place while at the bottom, and not once the reader scrolled up (IMM-2569)', async () => {
		// A ResizeObserver the test can fire for the stream's box, whose height the test sets.
		const watched: { cb: () => void; el: Element }[] = [];
		vi.stubGlobal(
			'ResizeObserver',
			class {
				constructor(private cb: () => void) {}
				observe(el: Element) {
					watched.push({ cb: this.cb, el });
				}
				disconnect() {}
			}
		);
		let streamH = 400;
		const rect = Element.prototype.getBoundingClientRect;
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			return this.querySelector(':scope > ol.stream') ? ({ height: streamH } as DOMRect) : rect.call(this);
		});
		const grow = async (h: number) => {
			streamH = h;
			for (const w of watched) if (w.el.querySelector(':scope > ol.stream')) w.cb();
			await vi.advanceTimersByTimeAsync(0);
		};
		try {
			const ctrl = await open([reply(1, 'Old reply.')]);
			expect(watched.some((w) => w.el.querySelector(':scope > ol.stream'))).toBe(true);
			await grow(400);
			scrollTo.mockClear();
			// The same entry count, a taller stream: a reply streaming into its entry.
			await grow(520);
			expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
			// A tap inside the stream (opening a card) makes the next growth the reader's own: not followed.
			scrollTo.mockClear();
			await fireEvent.click(screen.getByTestId('session-chat').querySelector('ol.stream')!);
			await grow(580);
			expect(scrollTo).not.toHaveBeenCalled();
			// Once the grace has passed, growth is followed again.
			await arrive(ctrl, [], 1);
			await grow(600);
			expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
			scrollTop = 100;
			await fireEvent.scroll(window);
			scrollTo.mockClear();
			await grow(640);
			expect(scrollTo).not.toHaveBeenCalled();
			ctrl.destroy();
		} finally {
			vi.unstubAllGlobals();
			vi.restoreAllMocks();
		}
	});

	it('does not repeat the announcement on polls that bring nothing new', async () => {
		const ctrl = await open([reply(1, 'Old reply.')]);
		await arrive(ctrl, [reply(2, 'Fresh.')], 2);
		const said = live();
		expect(said).toBe('Reply from Kit: Fresh.');
		await arrive(ctrl, [], 2);
		await arrive(ctrl, [], 2);
		expect(live()).toBe(said);
		ctrl.destroy();
	});

	it('announces a failed turn', async () => {
		const ctrl = await open([]);
		await arrive(ctrl, [ev(1, 'turn_completed', { turn_completed: { success: false, error: 'out of tokens' } })], 1);
		expect(live()).toBe('Turn failed: out of tokens');
		ctrl.destroy();
	});

	it('offers no jump button to a reader who scrolled up when nothing new has come', async () => {
		const ctrl = await open([reply(1, 'Old reply.')]);
		scrollTop = 100;
		await fireEvent.scroll(window);
		await arrive(ctrl, [], 1);
		expect(screen.queryByRole('button', { name: /Jump to latest/ })).toBeNull();
		ctrl.destroy();
	});

	it('a different session starts at the bottom and silent, even for a reader who had scrolled up', async () => {
		const ctrl = await open([reply(1, 'Old reply.')]);
		scrollTop = 100;
		await fireEvent.scroll(window);
		scrollTo.mockClear();
		const other = newConv({ ...conv, id: 'c-2' });
		other.events = [reply(1, 'Same key, other session.'), reply(2, 'Also there already.')] as never;
		const view = render(SessionThread, { ctrl, s: other });
		await vi.advanceTimersByTimeAsync(0);
		view.unmount();
		cleanup();
		// Mount-time behaviour of a second thread is covered above; switching inside one component:
		const first = newConv(conv);
		first.events = [reply(1, 'Old reply.')] as never;
		const r = render(SessionThread, { ctrl, s: first });
		await vi.advanceTimersByTimeAsync(0);
		scrollTop = 100;
		await fireEvent.scroll(window);
		scrollTo.mockClear();
		await r.rerender({ ctrl, s: other });
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'auto' });
		expect(screen.getByTestId('thread-live').textContent).toBe('');
		ctrl.destroy();
	});

	it('a queue action is announced, and focus lands on the heading when the button is gone', async () => {
		const queued = {
			n: 2,
			message: 'second one',
			queued: true,
			sent_at: '2026-01-01T00:00:02Z',
			consumed_at: null,
			completed_at: null,
			turn_id: '',
			created_by: 'u',
			attachments: []
		};
		getMock.mockResolvedValue({ session: conv, messages: [queued], view: { roots: [] } } as never);
		const row = {
			project_id: 'p', project_slug: 'p', project_name: 'P', organization_slug: 'o', session_id: 'c-1', n: 2, sender: 'u',
			prompt: 'second one', provider_id: 'pr', provider_name: 'P', model: 'm', state: 'queued', waiting: false,
			can_process_next: true, can_redirect: false, can_cancel: false, can_send_now: false, will_interrupt: false, position: 1, created_at: '2026-01-01T00:00:00Z'
		} as RequestItem;
		reqMock.mockResolvedValue({ requests: [row], truncated: false });
		moveMock.mockResolvedValue({} as never);
		const ctrl = await open([]);
		// The action moves the message out of the queue: no flags remain.
		reqMock.mockResolvedValue({ requests: [{ ...row, can_process_next: false }], truncated: false });
		const focusSpy = vi.spyOn(screen.getByRole('heading', { level: 2 }), 'focus');
		await fireEvent.click(screen.getByRole('button', { name: /Process next/ }));
		await vi.advanceTimersByTimeAsync(0);
		expect(focusSpy).toHaveBeenCalledWith({ preventScroll: true });
		expect(screen.getByTestId('thread-live').textContent).toBe('Request 2 will be processed next');
		expect(document.activeElement).toBe(screen.getByRole('heading', { level: 2 }));
		ctrl.destroy();
	});

	it('announces nothing while history loads page by page after open, then one reply when a new one arrives', async () => {
		const page1 = Array.from({ length: EVENTS_PAGE }, (_, i) => (i % 2 ? done(i + 1) : reply(i + 1, `Old ${i}. More.`)));
		const page2 = [reply(EVENTS_PAGE + 1, 'Last old one.'), done(EVENTS_PAGE + 2)];
		eventsMock
			.mockResolvedValueOnce({ events: page1, next_after_seq: EVENTS_PAGE } as never)
			.mockResolvedValueOnce({ events: page2, next_after_seq: EVENTS_PAGE + 2 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		// The thread is mounted on the empty session, before the first read has filled it.
		render(SessionThread, { ctrl, s: ctrl.session! });
		expect(live()).toBe('');
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session!.events).toHaveLength(EVENTS_PAGE + 2);
		expect(ctrl.session!.loaded).toBe(true);
		expect(live()).toBe('');
		await arrive(ctrl, [reply(EVENTS_PAGE + 3, 'Brand new. Really.')], EVENTS_PAGE + 3);
		expect(live()).toBe('Reply from Kit: Brand new.');
		ctrl.destroy();
	});

	it('a failed first read does not make the history news when it arrives later', async () => {
		getMock.mockRejectedValueOnce(new Error('down'));
		eventsMock.mockResolvedValueOnce({ events: [reply(1, 'Old.')], next_after_seq: 1 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		render(SessionThread, { ctrl, s: ctrl.session! });
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session!.loaded).toBe(false);
		await vi.advanceTimersByTimeAsync(1000);
		expect(ctrl.session!.loaded).toBe(true);
		expect(live()).toBe('');
		ctrl.destroy();
	});

	it('gives the composer sticky positioning in its own component', async () => {
		const css = (await import('./FollowUpBox.svelte?raw')).default;
		expect(css).toMatch(/\.follow\s*{[^}]*position:\s*sticky;[^}]*bottom:\s*0/);
	});
});
