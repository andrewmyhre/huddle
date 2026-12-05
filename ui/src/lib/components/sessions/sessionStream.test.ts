import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getSession, listSessionEvents, listSessionPage, listRequests, type Session } from '$lib/api';
import { SessionController, STREAM_BATCH_MS, STREAM_RETRY_AFTER_MS, IDLE_WATCH_MS } from './sessionController.svelte';
import { SessionEventStream, STREAM_MAX_FAILURES, STREAM_RETRY_MS, RESYNC_MAX, applyMessageDelta } from './eventStream';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listRequests: vi.fn()
	};
});

const getMock = vi.mocked(getSession);
const eventsMock = vi.mocked(listSessionEvents);
const listMock = vi.mocked(listSessionPage);
const reqMock = vi.mocked(listRequests);

class FakeES {
	static all: FakeES[] = [];
	closed = false;
	private ls = new Map<string, ((ev: Event) => void)[]>();
	constructor(public url: string) {
		FakeES.all.push(this);
	}
	addEventListener(t: string, f: (ev: Event) => void) {
		this.ls.set(t, [...(this.ls.get(t) ?? []), f]);
	}
	close() {
		this.closed = true;
	}
	fire(t: string, ev: Event) {
		for (const f of this.ls.get(t) ?? []) f(ev);
	}
	open() {
		this.fire('open', new Event('open'));
	}
	/** A data frame: no event name, so it is a 'message'. */
	send(seq: number, kind = 'tool_started') {
		this.fire('message', new MessageEvent('message', { data: JSON.stringify({ seq, kind, event: {}, received_at: 't' }) }));
	}
	/** A typed state frame (IMM-2648): session, messages or queue. */
	state(t: 'session' | 'messages' | 'messages_delta' | 'queue', data: unknown) {
		this.fire(t, new MessageEvent(t, { data: JSON.stringify(data) }));
	}
	frame(t: 'end' | 'error' | 'skipped', data: unknown) {
		this.fire(t, new MessageEvent(t, { data: JSON.stringify(data) }));
	}
	/** The browser's own connection error: a plain Event. */
	netError() {
		this.fire('error', new Event('error'));
	}
	get after(): string | null {
		return new URL(this.url, 'http://x').searchParams.get('after_seq');
	}
}
const cur = () => FakeES.all[FakeES.all.length - 1];
const live = () => FakeES.all.filter((s) => !s.closed);

function conv(id: string, status = 'running'): Session {
	return { id, title: id, status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}
function detail(c: Session, isLive: boolean) {
	return { session: c, messages: [], view: isLive ? { roots: [] } : null } as never;
}
/** Long enough that any timed re-read the controller still had would have fired many times. */
const LONG = 5 * 60 * 1000;
const tick = (ms = 0) => vi.advanceTimersByTimeAsync(ms);

async function openLive(org?: string) {
	const ctrl = new SessionController('p', org);
	ctrl.openSession(conv('a'));
	await tick();
	return ctrl;
}

beforeEach(() => {
	vi.useFakeTimers();
	FakeES.all = [];
	vi.stubGlobal('EventSource', FakeES);
	getMock.mockReset().mockResolvedValue(detail(conv('a'), true));
	eventsMock.mockReset().mockResolvedValue({ events: [], next_after_seq: 3 } as never);
	listMock.mockReset().mockResolvedValue({ sessions: [] } as never);
	reqMock.mockReset().mockResolvedValue({ requests: [] } as never);
});
afterEach(() => {
	vi.unstubAllGlobals();
	vi.useRealTimers();
});

describe('session event stream (IMM-2408)', () => {
	it('opens after the first load at the last seq, with the organization', async () => {
		const ctrl = await openLive('acme');
		expect(FakeES.all).toHaveLength(1);
		const u = new URL(cur().url, 'http://x');
		expect(u.pathname).toBe('/api/v1/projects/p/sessions/a/events/stream');
		expect(u.searchParams.get('after_seq')).toBe('3');
		expect(u.searchParams.get('organization')).toBe('acme');
		expect(u.searchParams.get('state')).toBe('true');
		ctrl.destroy();
	});

	it('does not open for a session that is not live', async () => {
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await tick();
		expect(FakeES.all).toHaveLength(0);
		ctrl.destroy();
	});

	it('appends live events without polling the events endpoint again', async () => {
		const ctrl = await openLive();
		const calls = eventsMock.mock.calls.length;
		cur().open();
		cur().send(4);
		cur().send(5);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([4, 5]);
		expect(ctrl.session?.afterSeq).toBe(5);
		expect(eventsMock).toHaveBeenCalledTimes(calls);
		ctrl.destroy();
	});

	it('never appends an event twice or out of order', async () => {
		const ctrl = await openLive();
		cur().send(4);
		cur().send(4);
		cur().send(3);
		cur().send(6);
		cur().send(5);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([4, 6]);
		ctrl.destroy();
	});

	/** Every REST read the open session could make on a timer. */
	const reads = () => getMock.mock.calls.length + eventsMock.mock.calls.length + reqMock.mock.calls.length + listMock.mock.calls.length;

	it('an open live session makes no timed REST requests while the stream is up (IMM-2648)', async () => {
		const ctrl = await openLive();
		cur().open();
		const before = reads();
		await tick(LONG);
		expect(reads()).toBe(before);
		// Events, of any kind, are no reason to read either.
		for (const [i, kind] of ['turn_started', 'message', 'turn_completed', 'state_changed', 'agent_finished'].entries()) cur().send(4 + i, kind);
		await tick(LONG);
		expect(reads()).toBe(before);
		ctrl.destroy();
	});

	it('a status change arrives on the stream, without a read', async () => {
		const ctrl = await openLive();
		const before = reads();
		cur().state('session', { session: conv('a', 'idle'), view: null });
		expect(ctrl.session?.session.status).toBe('idle');
		expect(ctrl.session?.view).toBeNull();
		await tick(LONG);
		expect(reads()).toBe(before);
		ctrl.destroy();
	});

	it('a renamed title arrives on the stream, without a read', async () => {
		const ctrl = await openLive();
		const before = reads();
		cur().state('session', { session: { ...conv('a'), title: 'Fix the build' }, view: { roots: [] } });
		expect(ctrl.session?.session.title).toBe('Fix the build');
		expect(ctrl.session?.view).toEqual({ roots: [] });
		await tick(LONG);
		expect(reads()).toBe(before);
		ctrl.destroy();
	});

	it("another participant's message arrives on the stream, without a read", async () => {
		const ctrl = await openLive();
		const before = reads();
		const m = { n: 1, prompt_id: 'conv-a-1', message: 'from someone else', created_by: 'u2', queued: false };
		cur().state('messages', { messages: [m] });
		expect(ctrl.session?.messages).toEqual([m]);
		await tick(LONG);
		expect(reads()).toBe(before);
		ctrl.destroy();
	});

	it('a queue change reads the queue once, and nothing else', async () => {
		const ctrl = await openLive();
		const gets = getMock.mock.calls.length;
		const events = eventsMock.mock.calls.length;
		const reqs = reqMock.mock.calls.length;
		reqMock.mockResolvedValue({ requests: [{ session_id: 'a', n: 2 }] } as never);
		cur().state('queue', { sig: 'x' });
		await tick(0);
		expect(reqMock).toHaveBeenCalledTimes(reqs + 1);
		expect(ctrl.requestOf('a', 2)).toBeDefined();
		await tick(LONG);
		expect(reqMock).toHaveBeenCalledTimes(reqs + 1);
		expect(getMock).toHaveBeenCalledTimes(gets);
		expect(eventsMock).toHaveBeenCalledTimes(events);
		ctrl.destroy();
	});

	it('a state frame of a closed stream or a replaced session is ignored', async () => {
		const ctrl = await openLive();
		const old = cur();
		getMock.mockResolvedValue(detail(conv('b'), true));
		ctrl.openSession(conv('b'));
		await tick();
		const reqs = reqMock.mock.calls.length;
		old.state('session', { session: conv('a', 'failed'), view: null });
		old.state('messages', { messages: [{ n: 9 }] });
		old.state('queue', { sig: 'z' });
		await tick(0);
		expect(ctrl.session?.session.id).toBe('b');
		expect(ctrl.session?.session.status).toBe('running');
		expect(ctrl.session?.messages).toEqual([]);
		expect(reqMock).toHaveBeenCalledTimes(reqs);
		ctrl.destroy();
	});

	it('a malformed state frame is ignored', async () => {
		const ctrl = await openLive();
		cur().state('session', { view: null });
		cur().state('messages', { messages: 'x' });
		expect(ctrl.session?.session.status).toBe('running');
		expect(ctrl.session?.messages).toEqual([]);
		ctrl.destroy();
	});

	it('skipped moves the cursor past the event and shows nothing', async () => {
		const ctrl = await openLive();
		cur().frame('skipped', { seq: 4, reason: 'undecodable' });
		cur().send(5);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([5]);
		cur().frame('skipped', { seq: 2, reason: 'undecodable' });
		expect(ctrl.session?.afterSeq).toBe(5);
		ctrl.destroy();
	});

	it('a dropped stream reconnects from the last seq without repeating events', async () => {
		const ctrl = await openLive();
		cur().open();
		cur().send(4);
		cur().send(5);
		const first = cur();
		first.netError();
		expect(first.closed).toBe(true);
		await tick(STREAM_RETRY_MS - 1);
		expect(FakeES.all).toHaveLength(1);
		await tick(1);
		expect(FakeES.all).toHaveLength(2);
		expect(cur().after).toBe('5');
		cur().open();
		cur().send(5);
		cur().send(6);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([4, 5, 6]);
		ctrl.destroy();
	});

	it('a retry:true error frame (shutdown) reconnects', async () => {
		const ctrl = await openLive();
		cur().send(4);
		const first = cur();
		first.frame('error', { reason: 'shutdown', retry: true });
		expect(first.closed).toBe(true);
		await tick(STREAM_RETRY_MS);
		expect(FakeES.all).toHaveLength(2);
		expect(cur().after).toBe('4');
		ctrl.destroy();
	});

	it('a retry:false error frame stops everything and says so', async () => {
		const ctrl = await openLive();
		cur().frame('error', { reason: 'unauthorized', retry: false });
		expect(cur().closed).toBe(true);
		expect(ctrl.session?.error).toMatch(/Sign in again/);
		const gets = getMock.mock.calls.length;
		await tick(LONG);
		expect(FakeES.all).toHaveLength(1);
		expect(getMock).toHaveBeenCalledTimes(gets);
		ctrl.destroy();
	});

	it('an end frame closes the stream and reads the session once more', async () => {
		const ctrl = await openLive();
		cur().send(4);
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		const gets = getMock.mock.calls.length;
		cur().frame('end', { status: 'idle' });
		expect(cur().closed).toBe(true);
		await tick(300);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		expect(listMock).toHaveBeenCalledTimes(1);
		// Then only the idle watch reads (IMM-3074), one read per IDLE_WATCH_MS, and opens no stream while idle.
		await tick(IDLE_WATCH_MS * 10);
		expect(getMock.mock.calls.length - gets).toBeGreaterThanOrEqual(9);
		expect(getMock.mock.calls.length - gets).toBeLessThanOrEqual(12);
		expect(FakeES.all).toHaveLength(1);
		ctrl.destroy();
	});

	it('an end frame while the server still shows it live polls, and tries the stream again later', async () => {
		const ctrl = await openLive();
		cur().frame('end', { status: 'idle' });
		await tick(300);
		expect(FakeES.all).toHaveLength(1);
		await tick(STREAM_RETRY_AFTER_MS);
		expect(FakeES.all).toHaveLength(2);
		ctrl.destroy();
	});

	it('without EventSource it polls every second', async () => {
		vi.unstubAllGlobals();
		const ctrl = await openLive();
		const gets = getMock.mock.calls.length;
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 2);
		expect(FakeES.all).toHaveLength(0);
		ctrl.destroy();
	});

	it('a stream that keeps failing falls back to polling, then recovers to the stream', async () => {
		const ctrl = await openLive();
		for (let i = 1; i < STREAM_MAX_FAILURES; i++) {
			cur().netError();
			await tick(STREAM_RETRY_MS * 2 ** (i - 1));
		}
		expect(FakeES.all).toHaveLength(STREAM_MAX_FAILURES);
		cur().netError();
		expect(live()).toHaveLength(0);
		await tick(0); // the give-up reads once at once
		const gets = getMock.mock.calls.length;
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 2);
		expect(FakeES.all).toHaveLength(STREAM_MAX_FAILURES);
		await tick(STREAM_RETRY_AFTER_MS);
		expect(FakeES.all).toHaveLength(STREAM_MAX_FAILURES + 1);
		cur().open();
		cur().send(4);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([4]);
		ctrl.destroy();
	});

	it('a stream that opens between failures does not count them against it', async () => {
		const ctrl = await openLive();
		for (let i = 0; i < STREAM_MAX_FAILURES * 2; i++) {
			cur().open();
			cur().netError();
			await tick(STREAM_RETRY_MS);
		}
		expect(live()).toHaveLength(1);
		ctrl.destroy();
	});

	it('a constructor that throws falls back to polling', async () => {
		vi.stubGlobal('EventSource', function () {
			throw new Error('blocked');
		});
		const ctrl = await openLive();
		const gets = getMock.mock.calls.length;
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		ctrl.destroy();
	});

	it('polling backs off 1s, 2s, 4s up to 30s while reads fail, and resets on success', async () => {
		vi.unstubAllGlobals();
		const ctrl = await openLive();
		getMock.mockRejectedValue(new Error('down'));
		let gets = getMock.mock.calls.length;
		await tick(1000); // the first failure: next in 1s
		for (const wait of [1000, 2000, 4000, 8000, 16000, 30000, 30000]) {
			gets = getMock.mock.calls.length;
			await tick(wait - 1);
			expect(getMock).toHaveBeenCalledTimes(gets);
			await tick(1);
			expect(getMock).toHaveBeenCalledTimes(gets + 1);
		}
		getMock.mockResolvedValue(detail(conv('a'), true));
		await tick(30000);
		gets = getMock.mock.calls.length;
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		ctrl.destroy();
	});

	it('closing the session closes the stream and stops every timer', async () => {
		const ctrl = await openLive();
		cur().send(4, 'message');
		ctrl.closeSession();
		expect(cur().closed).toBe(true);
		const gets = getMock.mock.calls.length;
		await tick(LONG);
		expect(getMock).toHaveBeenCalledTimes(gets);
		expect(live()).toHaveLength(0);
	});

	it('switching sessions closes the old stream and opens one for the new', async () => {
		const ctrl = await openLive();
		const first = cur();
		getMock.mockResolvedValue(detail(conv('b'), true));
		ctrl.openSession(conv('b'));
		await tick();
		expect(first.closed).toBe(true);
		expect(live()).toHaveLength(1);
		expect(cur().url).toContain('/sessions/b/');
		first.send(99);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([]);
		ctrl.destroy();
		expect(live()).toHaveLength(0);
	});

	it('a late frame from a closed stream is ignored', async () => {
		const ctrl = await openLive();
		const old = cur();
		ctrl.closeSession();
		old.send(4);
		old.netError();
		old.frame('end', {});
		await tick(STREAM_RETRY_MS * 4);
		expect(FakeES.all).toHaveLength(1);
		expect(ctrl.session).toBeNull();
	});

	it('a skipped event moves the cursor a reconnect resumes from', async () => {
		const ctrl = await openLive();
		cur().frame('skipped', { seq: 7, reason: 'undecodable' });
		expect(ctrl.session?.afterSeq).toBe(7);
		cur().netError();
		await tick(STREAM_RETRY_MS);
		expect(cur().after).toBe('7');
		ctrl.destroy();
	});

	it('does not open the stream while the first read fails, and does once a read succeeds', async () => {
		getMock.mockReset().mockRejectedValueOnce(new Error('down')).mockResolvedValue(detail(conv('a'), true));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await tick();
		expect(FakeES.all).toHaveLength(0);
		await tick(1000);
		expect(FakeES.all).toHaveLength(1);
		ctrl.destroy();
	});

	it('a denial marks the session gone', async () => {
		const ctrl = await openLive();
		cur().frame('error', { reason: 'unauthorized', retry: false });
		expect(ctrl.session?.gone).toBe(true);
		ctrl.destroy();
	});

	it('a read that finishes behind the stream does not move the cursor back', async () => {
		const ctrl = await openLive();
		let release!: (v: never) => void;
		eventsMock.mockReset().mockReturnValueOnce(new Promise<never>((r) => (release = r))).mockResolvedValue({ events: [], next_after_seq: 3 } as never);
		ctrl.reread();
		await tick(0);
		cur().send(4);
		cur().send(5);
		release({ events: [], next_after_seq: 3 } as never);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session?.afterSeq).toBe(5);
		ctrl.destroy();
	});

	it('closes the stream when a read finds the session no longer live', async () => {
		const ctrl = await openLive();
		const s = cur();
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		ctrl.reread();
		await tick(0);
		expect(s.closed).toBe(true);
		ctrl.destroy();
	});
});

describe('SessionEventStream', () => {
	function make(over: Partial<ConstructorParameters<typeof SessionEventStream>[0]> = {}) {
		const calls: string[] = [];
		let after = 0;
		const st = new SessionEventStream({
			url: (a) => `u?after_seq=${a}`,
			afterSeq: () => after,
			onEvent: (e) => calls.push(`event ${e.seq}`),
			onSkipped: (n) => calls.push(`skipped ${n}`),
			onEnd: () => calls.push('end'),
			onDenied: () => calls.push('denied'),
			onGiveUp: () => calls.push('giveup'),
			create: (u) => new FakeES(u),
			...over
		});
		return { st, calls, setAfter: (n: number) => (after = n) };
	}

	it('doubles the reconnect delay per failure in a row', async () => {
		const { st } = make();
		st.start();
		cur().netError();
		await tick(STREAM_RETRY_MS);
		expect(FakeES.all).toHaveLength(2);
		cur().netError();
		await tick(STREAM_RETRY_MS);
		expect(FakeES.all).toHaveLength(2);
		await tick(STREAM_RETRY_MS);
		expect(FakeES.all).toHaveLength(3);
		st.close();
	});

	it('an error frame without retry:true is a denial, and closes the source', () => {
		const { st, calls } = make();
		st.start();
		cur().frame('error', { reason: 'something' });
		expect(calls).toEqual(['denied']);
		expect(cur().closed).toBe(true);
	});

	it('an end frame closes the source', () => {
		const { st, calls } = make();
		st.start();
		cur().frame('end', {});
		expect(calls).toEqual(['end']);
		expect(cur().closed).toBe(true);
	});

	it('a skipped frame without a numeric seq is ignored', () => {
		const { st, calls } = make();
		st.start();
		cur().frame('skipped', { seq: 'x' });
		cur().frame('skipped', { seq: 3 });
		expect(calls).toEqual(['skipped 3']);
		st.close();
	});

	it('after close nothing is delivered and a pending reconnect does not fire', async () => {
		const { st, calls } = make();
		st.start();
		const first = cur();
		first.netError();
		st.close();
		await tick(STREAM_RETRY_MS * 4);
		expect(FakeES.all).toHaveLength(1);
		first.send(1);
		first.frame('skipped', { seq: 2 });
		first.frame('end', {});
		first.frame('error', { retry: false });
		first.open();
		expect(calls).toEqual([]);
	});

	it('reconnects from the cursor at the time of the reconnect', async () => {
		const { st, setAfter } = make();
		st.start();
		expect(cur().after).toBe('0');
		setAfter(9);
		cur().netError();
		await tick(STREAM_RETRY_MS);
		expect(cur().after).toBe('9');
		st.close();
	});
});

describe('loaded with the stream (IMM-2402)', () => {
	it('is true before the stream opens, so streamed events arrive after it', async () => {
		let atOpen: boolean | undefined;
		class Probe extends FakeES {
			constructor(url: string) {
				super(url);
				atOpen = ctrlRef?.session?.loaded;
			}
		}
		vi.stubGlobal('EventSource', Probe);
		let ctrlRef: SessionController | undefined;
		ctrlRef = new SessionController('p');
		ctrlRef.openSession(conv('a'));
		await tick();
		expect(atOpen).toBe(true);
		cur().send(4);
		await tick(STREAM_BATCH_MS);
		expect(ctrlRef.session?.loaded).toBe(true);
		expect(ctrlRef.session?.events.map((e) => e.seq)).toEqual([4]);
		ctrlRef.destroy();
	});

	it('stays false after a failed first read, and the stream does not open', async () => {
		getMock.mockReset().mockRejectedValue(new Error('down'));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await tick();
		expect(ctrl.session?.loaded).toBe(false);
		expect(FakeES.all).toHaveLength(0);
		ctrl.destroy();
	});
});

describe('reading on request while streaming (IMM-2648)', () => {
	it('reread reads the session now even though no timer is pending', async () => {
		const ctrl = await openLive();
		const gets = getMock.mock.calls.length;
		ctrl.reread();
		await tick(0);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		expect(live()).toHaveLength(1);
		ctrl.destroy();
	});
});

describe('reads and the stream agree (IMM-2648)', () => {
	it('a failed reread with a stream open is retried on the backoff and clears the error', async () => {
		const ctrl = await openLive();
		getMock.mockRejectedValueOnce(new Error('down'));
		ctrl.reread();
		await tick(0);
		expect(ctrl.session?.error).not.toBeNull();
		const gets = getMock.mock.calls.length;
		await tick(1000);
		expect(getMock).toHaveBeenCalledTimes(gets + 1);
		expect(ctrl.session?.error).toBeNull();
		expect(live()).toHaveLength(1);
		// And with the error cleared there is no timer again.
		const after = getMock.mock.calls.length;
		await tick(LONG);
		expect(getMock).toHaveBeenCalledTimes(after);
		ctrl.destroy();
	});

	it('a slow read that started before a state frame does not overwrite it', async () => {
		const ctrl = await openLive();
		let release!: (v: never) => void;
		getMock.mockReset().mockReturnValueOnce(new Promise<never>((r) => (release = r)));
		ctrl.reread();
		await tick(0);
		cur().state('session', { session: { ...conv('a'), title: 'Newer' }, view: null });
		cur().state('messages', { messages: [{ n: 1, message: 'newer' }] });
		release(detail({ ...conv('a'), title: 'Older' }, true) as never);
		await tick(0);
		expect(ctrl.session?.session.title).toBe('Newer');
		expect(ctrl.session?.messages).toEqual([{ n: 1, message: 'newer' }]);
		ctrl.destroy();
	});

	it('a read that started after the last state frame is applied', async () => {
		const ctrl = await openLive();
		cur().state('session', { session: { ...conv('a'), title: 'Newer' }, view: null });
		getMock.mockResolvedValue(detail({ ...conv('a'), title: 'Latest' }, true));
		ctrl.reread();
		await tick(0);
		expect(ctrl.session?.session.title).toBe('Latest');
		ctrl.destroy();
	});
});

describe('message deltas (IMM-2658)', () => {
	beforeEach(() => {
		vi.useFakeTimers();
		FakeES.all = [];
		vi.stubGlobal('EventSource', FakeES);
		getMock.mockReset();
		eventsMock.mockReset();
		listMock.mockReset();
		reqMock.mockReset();
		listMock.mockResolvedValue({ sessions: [], next_cursor: '' } as never);
		reqMock.mockResolvedValue({ requests: [] } as never);
		eventsMock.mockResolvedValue({ events: [] } as never);
		getMock.mockResolvedValue(detail(conv('a'), true));
	});
	afterEach(() => {
		vi.useRealTimers();
		vi.unstubAllGlobals();
	});
	const reads = () => getMock.mock.calls.length + eventsMock.mock.calls.length + reqMock.mock.calls.length + listMock.mock.calls.length;
	const m = (n: number, extra: object = {}) => ({ n, prompt_id: `conv-a-${n}`, message: `m${n}`, reply: '', ...extra });

	it('asks for deltas', async () => {
		const ctrl = await openLive();
		expect(new URL(cur().url, 'http://x').searchParams.get('delta')).toBe('true');
		ctrl.destroy();
	});

	it('merges a completion, a send and a consume into the list a fresh read would give', async () => {
		const ctrl = await openLive();
		const before = reads();
		cur().state('messages', { v: 1, messages: [m(1), m(2, { queued: true })] });
		// a completion of message 1
		cur().state('messages_delta', { v: 2, prev: 1, messages: [m(1, { reply: 'done', success: true })] });
		// a send: message 3 is new
		cur().state('messages_delta', { v: 3, prev: 2, messages: [m(3, { queued: true })] });
		// a consume: message 2 is taken in
		cur().state('messages_delta', { v: 4, prev: 3, messages: [m(2, { queued: false })] });
		const fresh = [m(1, { reply: 'done', success: true }), m(2, { queued: false }), m(3, { queued: true })];
		expect(ctrl.session?.messages).toEqual(fresh);
		await tick(LONG);
		expect(reads()).toBe(before);
		ctrl.destroy();
	});

	it('ignores a repeated delta', async () => {
		const ctrl = await openLive();
		cur().state('messages', { v: 1, messages: [m(1)] });
		cur().state('messages_delta', { v: 2, prev: 1, messages: [m(1, { reply: 'a' })] });
		const n = FakeES.all.length;
		cur().state('messages_delta', { v: 2, prev: 1, messages: [m(1, { reply: 'stale' })] });
		expect(ctrl.session?.messages).toEqual([m(1, { reply: 'a' })]);
		// A repeat is dropped, not treated as a gap: no reconnect.
		expect(FakeES.all).toHaveLength(n);
		expect(live()).toHaveLength(1);
		ctrl.destroy();
	});

	it('on a version gap keeps the list, reopens the stream, and takes the full list it sends', async () => {
		const ctrl = await openLive();
		const first = cur();
		first.state('messages', { v: 1, messages: [m(1)] });
		first.state('messages_delta', { v: 3, prev: 2, messages: [m(2, { reply: 'lost the frame before' })] });
		expect(ctrl.session?.messages).toEqual([m(1)]);
		expect(first.closed).toBe(true);
		expect(live()).toHaveLength(1);
		const second = cur();
		expect(second).not.toBe(first);
		// the reconnect sends the whole list again, at v 1
		second.state('messages', { v: 1, messages: [m(1), m(2, { reply: 'full' })] });
		expect(ctrl.session?.messages).toEqual([m(1), m(2, { reply: 'full' })]);
		// and its deltas apply to that version
		second.state('messages_delta', { v: 2, prev: 1, messages: [m(2, { reply: 'full+' })] });
		expect(ctrl.session?.messages).toEqual([m(1), m(2, { reply: 'full+' })]);
		ctrl.destroy();
	});

	it('after a resync the merged list equals what a fresh full frame gives', async () => {
		const ctrl = await openLive();
		cur().state('messages', { v: 1, messages: [m(1), m(2)] });
		cur().state('messages_delta', { v: 2, prev: 1, messages: [m(2, { reply: 'x' })] });
		cur().state('messages_delta', { v: 9, prev: 8, messages: [m(3)] }); // gap
		const server = [m(1), m(2, { reply: 'x' }), m(3, { reply: 'y' }), m(4)];
		cur().state('messages', { v: 1, messages: server });
		cur().state('messages_delta', { v: 2, prev: 1, messages: [m(4, { reply: 'z' })] });
		const fresh = [m(1), m(2, { reply: 'x' }), m(3, { reply: 'y' }), m(4, { reply: 'z' })];
		expect(ctrl.session?.messages).toEqual(fresh);
		ctrl.destroy();
	});

	it('caps resyncs: past the cap a gap takes the backoff path instead of reconnecting at once', async () => {
		const ctrl = await openLive();
		for (let i = 0; i < RESYNC_MAX; i++) {
			cur().state('messages_delta', { v: 5, prev: 4, messages: [m(1)] });
			expect(live()).toHaveLength(1);
		}
		const n = FakeES.all.length;
		cur().state('messages_delta', { v: 5, prev: 4, messages: [m(1)] });
		expect(live()).toHaveLength(0);
		expect(FakeES.all).toHaveLength(n);
		await tick(STREAM_RETRY_MS);
		expect(live()).toHaveLength(1);
		ctrl.destroy();
	});

	it('a full frame from a server with no version resets it', async () => {
		const ctrl = await openLive();
		cur().state('messages', { v: 5, messages: [m(1)] });
		cur().state('messages', { messages: [m(1), m(2)] });
		cur().state('messages_delta', { v: 1, prev: 0, messages: [m(2, { reply: 'x' })] });
		expect(ctrl.session?.messages).toEqual([m(1), m(2, { reply: 'x' })]);
		ctrl.destroy();
	});

	it('applyMessageDelta replaces by n, keeps n order and reports duplicate and gap', () => {
		const held = [m(1), m(3)] as never[];
		const r = applyMessageDelta(held, 4, { v: 5, prev: 4, messages: [m(2), m(3, { reply: 'r' })] as never[] });
		expect(r).toEqual({ messages: [m(1), m(2), m(3, { reply: 'r' })], v: 5 });
		expect(applyMessageDelta(held, 4, { v: 4, prev: 3, messages: [] })).toBe('duplicate');
		expect(applyMessageDelta(held, 4, { v: 6, prev: 5, messages: [] })).toBe('gap');
	});
});
