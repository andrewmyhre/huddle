import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError, createSession, setSessionPermissionMode, answerPermission, getSession, listSessionEvents, listSessionPage, stopSession, type Session } from '$lib/api';
import { SessionController, IDLE_WATCH_MS } from './sessionController.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		createSession: vi.fn(),
		listSessionEvents: vi.fn(),
		stopSession: vi.fn(),
		setSessionPermissionMode: vi.fn(),
		answerPermission: vi.fn()
	};
});

const getMock = getSession as ReturnType<typeof vi.fn>;
const eventsMock = listSessionEvents as ReturnType<typeof vi.fn>;
const listMock = listSessionPage as ReturnType<typeof vi.fn>;

function conv(id: string, status = 'running'): Session {
	return { id, title: id, status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}

function detail(c: Session, live: boolean) {
	return { session: c, messages: [], view: live ? { roots: [] } : null };
}

beforeEach(() => {
	vi.useFakeTimers();
	getMock.mockReset();
	eventsMock.mockReset();
	listMock.mockReset();
	listMock.mockResolvedValue({ sessions: [] });
	eventsMock.mockResolvedValue({ events: [], next_after_seq: 0 });
});

afterEach(() => {
	Object.defineProperty(document, 'hidden', { configurable: true, get: () => false });
	vi.useRealTimers();
});

describe('SessionController poll chain', () => {
	it('polls every second while live and, once it ends, reloads the list and watches slowly', async () => {
		const c = conv('a');
		getMock.mockResolvedValueOnce(detail(c, true)).mockResolvedValueOnce(detail(conv('a', 'idle'), false));
		const ctrl = new SessionController('p');
		ctrl.openSession(c);
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(1000);
		expect(getMock).toHaveBeenCalledTimes(2);
		expect(listMock).toHaveBeenCalledTimes(1);
		// Not every second: an idle session is read at IDLE_WATCH_MS.
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS - 1);
		expect(getMock).toHaveBeenCalledTimes(2);
		ctrl.destroy();
	});

	// IMM-3074: the server stores a notice for an idle session and starts the agent on a goal by itself; the open
	// view has no stream then, so only a watch shows either.
	it('an open idle session shows a server-originated event and a run it did not start, without a reload', async () => {
		const idle = conv('a', 'idle');
		getMock.mockResolvedValue(detail(idle, false));
		eventsMock.mockResolvedValue({ events: [], next_after_seq: 0 });
		const ctrl = new SessionController('p');
		ctrl.openSession(idle);
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session?.events).toHaveLength(0);
		const notice = { seq: 1, kind: 'notice', notice: { code: 'goal_changed', text: 'A set the goal: x' } };
		eventsMock.mockResolvedValue({ events: [notice], next_after_seq: 1 });
		getMock.mockResolvedValue(detail(conv('a', 'running'), true));
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS);
		expect(ctrl.session?.events.map((e) => e.seq)).toEqual([1]);
		expect(ctrl.session?.session.status).toBe('running');
		ctrl.destroy();
	});

	function setHidden(h: boolean) {
		Object.defineProperty(document, 'hidden', { configurable: true, get: () => h });
		document.dispatchEvent(new Event('visibilitychange'));
	}

	it('the idle watch pauses in a hidden tab and reads at once when it is visible again', async () => {
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await vi.advanceTimersByTimeAsync(0);
		setHidden(true);
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS); // the pending timer fires once and does not re-arm
		const n = getMock.mock.calls.length;
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS * 5);
		expect(getMock.mock.calls.length).toBe(n);
		setHidden(false);
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock.mock.calls.length).toBe(n + 1);
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS);
		expect(getMock.mock.calls.length).toBe(n + 2);
		ctrl.destroy();
		// The listener is gone with the controller.
		setHidden(true);
		setHidden(false);
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS * 3);
		expect(getMock.mock.calls.length).toBe(n + 2);
	});

	it.each([401, 403])('a %i ends the idle watch', async (status) => {
		getMock.mockRejectedValue(new ApiError(status, 'GET x'));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await vi.advanceTimersByTimeAsync(0);
		const n = getMock.mock.calls.length;
		await vi.advanceTimersByTimeAsync(120000);
		expect(getMock.mock.calls.length).toBe(n);
		ctrl.destroy();
	});

	it.each(['closeSession', 'destroy'] as const)('no idle watch timer survives %s', async (how) => {
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await vi.advanceTimersByTimeAsync(0);
		const n = getMock.mock.calls.length;
		expect(vi.getTimerCount()).toBeGreaterThan(0);
		ctrl[how]();
		// A stale timer would only fire into poll()'s generation guard and read nothing, so count the timers too.
		expect(vi.getTimerCount()).toBe(0);
		await vi.advanceTimersByTimeAsync(IDLE_WATCH_MS * 10);
		expect(getMock.mock.calls.length).toBe(n);
		ctrl.destroy();
	});

	it('a gone session is not watched', async () => {
		getMock.mockRejectedValue(new ApiError(404, 'gone'));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await vi.advanceTimersByTimeAsync(0);
		const n = getMock.mock.calls.length;
		await vi.advanceTimersByTimeAsync(60000);
		expect(getMock.mock.calls.length).toBeLessThanOrEqual(n + 1);
		ctrl.destroy();
	});

	it('a poll for a closed session neither writes nor schedules another', async () => {
		let release!: (v: unknown) => void;
		getMock.mockReturnValueOnce(new Promise((r) => (release = r)));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		ctrl.closeSession();
		release(detail(conv('a'), true));
		await vi.advanceTimersByTimeAsync(5000);
		expect(getMock).toHaveBeenCalledTimes(1);
		expect(eventsMock).not.toHaveBeenCalled();
		expect(ctrl.session).toBeNull();
	});

	it('destroy stops a pending poll', async () => {
		getMock.mockResolvedValue(detail(conv('a'), true));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		ctrl.destroy();
		await vi.advanceTimersByTimeAsync(5000);
		expect(getMock).toHaveBeenCalledTimes(1);
	});

	it('keeps paging a short page while has_more is set (byte-budget cut)', async () => {
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		eventsMock
			.mockResolvedValueOnce({ events: [{ seq: 1 }, { seq: 2 }], next_after_seq: 2, has_more: true })
			.mockResolvedValueOnce({ events: [{ seq: 3 }], next_after_seq: 3, has_more: false });
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session?.events).toHaveLength(3);
		expect(eventsMock).toHaveBeenCalledTimes(2);
		expect(eventsMock).toHaveBeenLastCalledWith(undefined, 'p', 'a', 2, 500);
		ctrl.destroy();
	});

	it('pages events until a short page and keeps the cursor', async () => {
		const full = Array.from({ length: 500 }, (_, i) => ({ seq: i + 1 }));
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		eventsMock
			.mockResolvedValueOnce({ events: full, next_after_seq: 500 })
			.mockResolvedValueOnce({ events: [{ seq: 501 }], next_after_seq: 501 });
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session?.events).toHaveLength(501);
		expect(ctrl.session?.afterSeq).toBe(501);
		expect(eventsMock).toHaveBeenLastCalledWith(undefined, 'p', 'a', 500, 500);
		ctrl.destroy();
	});
});

describe('SessionController URL sync (IMM-2401)', () => {
	it('opens the URL session by id, closes on the list URL, and does not refetch an open one', async () => {
		getMock.mockResolvedValue(detail(conv('a', 'idle'), false));
		const ctrl = new SessionController('p');
		await ctrl.sync('a');
		expect(ctrl.session?.id).toBe('a');
		expect(ctrl.fetching).toBe(false);
		await vi.advanceTimersByTimeAsync(0);
		const calls = getMock.mock.calls.length;
		await ctrl.sync('a');
		await vi.advanceTimersByTimeAsync(0);
		expect(getMock).toHaveBeenCalledTimes(calls);
		await ctrl.sync(undefined);
		expect(ctrl.session).toBeNull();
		ctrl.destroy();
	});

	it('a 404 is a not-found message, and any other error is not', async () => {
		const ctrl = new SessionController('p');
		getMock.mockRejectedValueOnce(new ApiError(404));
		await ctrl.sync('x');
		expect(ctrl.session).toBeNull();
		expect(ctrl.openError).toMatchObject({ id: 'x', notFound: true });
		getMock.mockRejectedValueOnce(new ApiError(500));
		await ctrl.sync('y');
		expect(ctrl.openError?.notFound).toBe(false);
		await ctrl.sync(undefined);
		expect(ctrl.openError).toBeNull();
		ctrl.destroy();
	});

	it('422 (a malformed id) reads as not found, and 403 as no permission', async () => {
		const ctrl = new SessionController('p');
		getMock.mockRejectedValueOnce(new ApiError(422));
		await ctrl.sync('not-a-uuid');
		expect(ctrl.openError).toMatchObject({ notFound: true, message: 'This session was not found, or you do not have access to it.' });
		getMock.mockRejectedValueOnce(new ApiError(403));
		await ctrl.sync('z');
		expect(ctrl.openError).toMatchObject({ notFound: false, message: "You do not have permission to view this project's sessions." });
		ctrl.destroy();
	});

	it('a slow fetch for a superseded id does not open it', async () => {
		let release!: (v: unknown) => void;
		getMock.mockReturnValueOnce(new Promise((r) => (release = r)));
		const ctrl = new SessionController('p');
		const slow = ctrl.sync('a');
		await ctrl.sync(undefined);
		release(detail(conv('a', 'idle'), false));
		await slow;
		expect(ctrl.session).toBeNull();
		ctrl.destroy();
	});

	it('a started session opens and navigates to its URL', async () => {
		getMock.mockResolvedValue(detail(conv('n', 'idle'), false));
		(createSession as ReturnType<typeof vi.fn>).mockResolvedValue(conv('n', 'idle'));
		const ctrl = new SessionController('p');
		const opened = vi.fn();
		ctrl.nav = { opened, list: vi.fn() };
		ctrl.providerID = 'pr';
		ctrl.model = 'm';
		ctrl.firstMessage = 'hi';
		await ctrl.start();
		expect(ctrl.session?.id).toBe('n');
		expect(opened).toHaveBeenCalledWith('n');
		ctrl.destroy();
	});

	it('back navigates when the shell set nav, else closes', () => {
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		const list = vi.fn();
		ctrl.nav = { opened: vi.fn(), list };
		ctrl.back();
		expect(list).toHaveBeenCalledTimes(1);
		expect(ctrl.session).not.toBeNull();
		ctrl.nav = null;
		ctrl.back();
		expect(ctrl.session).toBeNull();
		ctrl.destroy();
	});
});

describe('SessionController attachments (IMM-2433)', () => {
	const file = (name: string) => new File(['x'], name, { type: 'text/plain' });
	let calls: string[];
	let gate: (() => void)[];
	beforeEach(() => {
		calls = [];
		gate = [];
		vi.stubGlobal(
			'fetch',
			vi.fn(async (url: string, init: RequestInit) => {
				calls.push(`${init.method} ${url}`);
				return new Response('{}', { status: 201 });
			})
		);
	});
	afterEach(() => vi.unstubAllGlobals());

	it('empties the new-session tray after a start, deleting nothing', async () => {
		(createSession as ReturnType<typeof vi.fn>).mockResolvedValue(conv('n'));
		getMock.mockResolvedValue(detail(conv('n'), true));
		const ctrl = new SessionController('p');
		ctrl.providerID = 'prov';
		ctrl.model = 'm';
		ctrl.firstMessage = 'hi';
		ctrl.newTray.add([file('a.txt')]);
		await vi.advanceTimersByTimeAsync(0);
		await ctrl.start();
		expect(ctrl.newTray.items).toHaveLength(0);
		expect(calls.filter((c) => c.startsWith('DELETE'))).toHaveLength(0);
		ctrl.destroy();
	});

	it('refuses a drop on an open session that is stopping, rather than taking it into a hidden tray', () => {
		const ctrl = new SessionController('p');
		ctrl.loading = false;
		ctrl.openSession(conv('a', 'idle'));
		ctrl.stopping = true;
		expect(ctrl.dropFiles([file('a.txt')])).toBe(false);
		expect(ctrl.followTray.items).toHaveLength(0);
		expect(ctrl.newTray.items).toHaveLength(0);
		ctrl.destroy();
	});

	it('closing the session discards the draft files, but not those of a send in flight', async () => {
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a', 'idle'));
		ctrl.followTray.add([file('a.txt')]);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.closeSession();
		await vi.advanceTimersByTimeAsync(0);
		expect(calls.filter((c) => c.startsWith('DELETE'))).toHaveLength(1);

		calls.length = 0;
		ctrl.openSession(conv('b', 'idle'));
		ctrl.followTray.add([file('b.txt')]);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.sending = true;
		ctrl.closeSession();
		await vi.advanceTimersByTimeAsync(0);
		expect(calls.filter((c) => c.startsWith('DELETE'))).toHaveLength(0);
		expect(ctrl.followTray.items).toHaveLength(0);
		ctrl.destroy();
	});

	it('destroy releases the previews of both trays', () => {
		const revoke = vi.fn();
		vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: () => 'blob:x', revokeObjectURL: revoke }));
		const ctrl = new SessionController('p');
		ctrl.newTray.add([new File(['x'], 'a.png', { type: 'image/png' })]);
		ctrl.followTray.add([new File(['x'], 'b.png', { type: 'image/png' })]);
		ctrl.destroy();
		expect(revoke).toHaveBeenCalledTimes(2);
	});

	it('refuses a drop while a send or a start is in flight, and passes the folder count on', () => {
		const ctrl = new SessionController('p');
		ctrl.loading = false;
		ctrl.openSession(conv('a', 'idle'));
		ctrl.sending = true;
		expect(ctrl.dropFiles([file('a.txt')])).toBe(false);
		expect(ctrl.followTray.items).toHaveLength(0);
		ctrl.sending = false;
		expect(ctrl.dropFiles([file('a.txt')], 1)).toBe(true);
		expect(ctrl.followTray.items).toHaveLength(1);
		expect(ctrl.followTray.notice).toContain('Folders');
		ctrl.closeSession();
		ctrl.starting = true;
		expect(ctrl.dropFiles([file('b.txt')])).toBe(false);
		expect(ctrl.newTray.items).toHaveLength(0);
		ctrl.starting = false;
		expect(ctrl.dropFiles([], 1)).toBe(true);
		expect(ctrl.newTray.notice).toContain('Folders');
		ctrl.destroy();
	});
});

describe('refusesImage (IMM-2484)', async () => {
	const { refusesImage } = await import('./sessionController.svelte');
	const { ApiError } = await import('$lib/api');
	const at = (status: number, location: string) =>
		new ApiError(status, 'POST x', { title: 'x', status, detail: 'x', errors: [{ location, message: 'm', value: 'v' }] } as never);
	it('is a 422 naming body.image_id, and nothing else', () => {
		expect(refusesImage(at(422, 'body.image_id'))).toBe(true);
		expect(refusesImage(at(409, 'body.image_id'))).toBe(false);
		expect(refusesImage(at(422, 'body.model'))).toBe(false);
		expect(refusesImage(new Error('x'))).toBe(false);
	});
});

describe('SessionController stop from a listed row (IMM-2491)', () => {
	const stopMock = stopSession as ReturnType<typeof vi.fn>;

	it('sends one stop per row while one is out, and patches the open session at once', async () => {
		stopMock.mockReset();
		let answer!: (v: unknown) => void;
		stopMock.mockReturnValue(new Promise((r) => (answer = r)));
		const c = conv('a', 'running');
		getMock.mockResolvedValue(detail(c, true));
		const ctrl = new SessionController('p');
		ctrl.openSession(c);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.saved = [c, conv('b', 'idle')];
		void ctrl.stop(c);
		void ctrl.stop(c);
		expect(stopMock).toHaveBeenCalledTimes(1);
		expect(ctrl.stopping).toBe(true);
		expect(ctrl.stoppingIDs).toEqual(['a']);
		answer({ session: conv('a', 'stopped'), messages: [], view: null });
		await Promise.resolve();
		await Promise.resolve();
		// No timer has run: the answer itself patched the thread and the row.
		expect(ctrl.session?.session.status).toBe('stopped');
		expect(ctrl.session?.view).toBeNull();
		expect(ctrl.saved.map((x) => x.status)).toEqual(['stopped', 'idle']);
		expect(ctrl.stopping).toBe(false);
		expect(ctrl.stoppingIDs).toEqual([]);
		ctrl.destroy();
	});

	it('stopping another row leaves the open session, its stopping flag and its thread alone', async () => {
		stopMock.mockReset();
		stopMock.mockResolvedValue({ session: conv('b', 'stopped'), messages: [], view: null });
		const a = conv('a', 'running');
		getMock.mockResolvedValue(detail(a, true));
		const ctrl = new SessionController('p');
		ctrl.openSession(a);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.saved = [a, conv('b', 'idle')];
		const p = ctrl.stop(ctrl.saved[1]);
		expect(ctrl.stopping).toBe(false);
		await p;
		expect(ctrl.session?.session.status).toBe('running');
		expect(ctrl.saved.map((x) => x.status)).toEqual(['running', 'stopped']);
		ctrl.destroy();
	});

	it('sends nothing while the open session\'s live view says a stop is under way', async () => {
		stopMock.mockReset();
		const c = conv('a', 'running');
		getMock.mockResolvedValue({ session: c, messages: [], view: { roots: [], stopping: true } });
		const ctrl = new SessionController('p');
		ctrl.openSession(c);
		await vi.advanceTimersByTimeAsync(0);
		await ctrl.stop(c);
		expect(stopMock).not.toHaveBeenCalled();
		ctrl.destroy();
	});

	it('keeps errors by row', async () => {
		stopMock.mockReset();
		stopMock.mockRejectedValue(new ApiError(409, 'POST stop', { title: 'Conflict', status: 409, detail: 'the conversation has ended' } as never));
		const ctrl = new SessionController('p');
		ctrl.saved = [conv('a', 'running'), conv('b', 'idle')];
		await ctrl.stop(ctrl.saved[1]);
		expect(ctrl.stopErrors).toEqual({ b: 'This session had already ended.' });
		ctrl.destroy();
	});
});

describe('SessionController permission mode (IMM-2581)', () => {
	const setMock = setSessionPermissionMode as ReturnType<typeof vi.fn>;

	it('sets the mode, shows it at once and reads the session again', async () => {
		getMock.mockResolvedValue(detail(conv('a'), true));
		setMock.mockResolvedValue({ mode: 'auto', previous: 'ask', allowedPending: 1 });
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		const reads = getMock.mock.calls.length;
		getMock.mockResolvedValue(detail({ ...conv('a'), permission_mode: 'ask' } as Session, true));
		const change = await ctrl.setPermissionMode('auto');
		expect(setMock.mock.calls[0].slice(1)).toEqual(['p', 'a', 'auto']);
		expect(change?.allowedPending).toBe(1);
		// Shown before any re-read lands, whatever the poll then says.
		expect(ctrl.session?.session.permission_mode).toBe('auto');
		expect(getMock.mock.calls.length).toBeGreaterThanOrEqual(reads);
		ctrl.destroy();
	});

	it('a refusal throws and leaves the mode alone', async () => {
		getMock.mockResolvedValue(detail(conv('a'), true));
		setMock.mockRejectedValue(new ApiError(403, 'PUT x'));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		await expect(ctrl.setPermissionMode('auto')).rejects.toBeInstanceOf(ApiError);
		expect(ctrl.session?.session.permission_mode).toBeUndefined();
		ctrl.destroy();
	});

	it('does not write the mode into another session opened meanwhile', async () => {
		getMock.mockResolvedValue(detail(conv('a'), true));
		let release!: (v: unknown) => void;
		setMock.mockReturnValue(new Promise((r) => (release = r)));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		const pending = ctrl.setPermissionMode('auto');
		getMock.mockResolvedValue(detail(conv('b'), true));
		ctrl.openSession(conv('b'));
		await vi.advanceTimersByTimeAsync(0);
		release({ mode: 'auto', previous: 'ask', allowedPending: 0 });
		await pending;
		expect(ctrl.session?.id).toBe('b');
		expect(ctrl.session?.session.permission_mode).toBeUndefined();
		ctrl.destroy();
	});
});

describe('SessionController answerPrompt (IMM-2582)', () => {
	const answerMock = answerPermission as ReturnType<typeof vi.fn>;

	it('says false and sends nothing when no session is open', async () => {
		const ctrl = new SessionController('p');
		expect(await ctrl.answerPrompt('r1', { allow: true })).toBe(false);
		expect(answerMock).not.toHaveBeenCalled();
		ctrl.destroy();
	});

	it('says true once the answer was sent', async () => {
		getMock.mockResolvedValue(detail(conv('a'), true));
		answerMock.mockResolvedValue(undefined);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		expect(await ctrl.answerPrompt('r1', { allow: true })).toBe(true);
		expect(answerMock.mock.calls[0].slice(1)).toEqual(['p', 'a', 'r1', { allow: true }]);
		ctrl.destroy();
	});
});

describe('another client sees a mode change through the poll (IMM-2581)', () => {
	it('shows the mode a later read carries, with no push needed', async () => {
		const c = { ...conv('a'), permission_mode: 'ask' } as Session;
		getMock.mockResolvedValueOnce(detail(c, true)).mockResolvedValue(detail({ ...c, permission_mode: 'auto' } as Session, true));
		const ctrl = new SessionController('p');
		ctrl.openSession(c);
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.session?.session.permission_mode).toBe('ask');
		await vi.advanceTimersByTimeAsync(1000);
		expect(ctrl.session?.session.permission_mode).toBe('auto');
		ctrl.destroy();
	});
});

describe('SessionController input support (IMM-2718)', () => {
	const providers = [
		{
			id: 'p1',
			name: 'P',
			accepts_temperature: true,
			models: ['vl', 'txt'],
			model_capabilities: [
				{ model: 'vl', images: 'yes', pdfs: 'no', source: 'detected' },
				{ model: 'txt', images: 'no', pdfs: 'no', source: 'detected' }
			]
		}
	];

	it('the new-session composer follows the chosen provider and model', () => {
		const ctrl = new SessionController('p');
		ctrl.providers = providers as never;
		ctrl.providerID = 'p1';
		ctrl.model = 'txt';
		expect(ctrl.newInputSupport).toEqual({ images: 'no', pdfs: 'no' });
		ctrl.model = 'vl';
		expect(ctrl.newInputSupport).toEqual({ images: 'yes', pdfs: 'no' });
		ctrl.model = 'unlisted';
		expect(ctrl.newInputSupport).toEqual({ images: 'unknown', pdfs: 'unknown' });
	});

	it('the follow-up composer follows the open session provider (by name) and model', () => {
		const ctrl = new SessionController('p');
		ctrl.providers = providers as never;
		const c = { ...conv('a', 'idle'), model: 'txt' } as Session;
		ctrl.session = { session: c, messages: [], view: null } as never;
		expect(ctrl.followInputSupport).toEqual({ images: 'no', pdfs: 'no' });
		ctrl.session = { session: { ...c, provider_name: 'Gone' }, messages: [], view: null } as never;
		expect(ctrl.followInputSupport).toEqual({ images: 'unknown', pdfs: 'unknown' });
	});
});
