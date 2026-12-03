import { describe, it, expect, vi, beforeEach } from 'vitest';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, stopSession: vi.fn(), deleteSession: vi.fn(), cancelTurn: vi.fn() };
});
import { followUpKey, loadDraft, saveDraft } from '$lib/drafts';
import { ApiError, stopSession, deleteSession, cancelTurn } from '$lib/api';
import { BULK_ACTIONS, BULK_CONCURRENCY, STOP_TIMEOUT_MS, actOnRow, rowReason, runBulk, stopConflict, summarize, type BulkRow } from './bulkActions';

const stop = stopSession as ReturnType<typeof vi.fn>;
const del = deleteSession as ReturnType<typeof vi.fn>;
const cancel = cancelTurn as ReturnType<typeof vi.fn>;
const [STOP, DELETE, CANCEL] = [BULK_ACTIONS.find((a) => a.id === 'stop')!, BULK_ACTIONS.find((a) => a.id === 'delete')!, BULK_ACTIONS.find((a) => a.id === 'cancel-turn')!];
const all = { canStop: () => true, canDelete: () => true };

const row = (id: string, project = 'p', org = 'o', status: BulkRow['status'] = 'stopped'): BulkRow => ({
	id,
	title: id,
	status,
	project: { id: project, slug: project, name: project },
	organization: { id: org, slug: org, name: org }
});
const err = (status: number) => new ApiError(status, 'x', { title: 'T', status, detail: `detail ${status}` } as never);

beforeEach(() => {
	stop.mockReset();
	del.mockReset();
	cancel.mockReset();
});

describe('actOnRow', () => {
	it('stop: ok, already ended (409) is not an error, 404 is gone, 403 refused, 503 failed', async () => {
		stop.mockResolvedValueOnce({});
		expect((await actOnRow(STOP, row('a'))).kind).toBe('ok');
		stop.mockRejectedValueOnce(new ApiError(409, 'x', { title: 'Conflict', status: 409, detail: 'the conversation has ended' } as never));
		expect(await actOnRow(STOP, row('b'))).toMatchObject({ kind: 'ended', text: 'Already ended.' });
		stop.mockRejectedValueOnce(err(404));
		expect(await actOnRow(STOP, row('c'))).toMatchObject({ kind: 'ended', text: 'Already gone.' });
		stop.mockRejectedValueOnce(err(403));
		expect((await actOnRow(STOP, row('d'))).kind).toBe('refused');
		stop.mockRejectedValueOnce(err(503));
		expect(await actOnRow(STOP, row('e'))).toMatchObject({ kind: 'failed', text: expect.stringContaining('try again') });
		stop.mockRejectedValueOnce(err(500));
		expect((await actOnRow(STOP, row('f'))).kind).toBe('failed');
		stop.mockRejectedValueOnce(new TypeError('offline'));
		expect(await actOnRow(STOP, row('g'))).toMatchObject({ kind: 'failed', text: 'Could not reach the server.' });
	});

	it('stop 409 reads the detail, not the listed status (IMM-2466): only the ended detail is already ended', async () => {
		const problem = (detail: string) => new ApiError(409, 'x', { title: 'Conflict', status: 409, detail } as never);
		const elsewhere = 'the session is in flight on another server; try again shortly';
		const harness = 'a harness of the session is still running, on another server or shutting down; try again shortly';
		for (const status of ['queued', 'running', 'idle', 'stopped', 'failed', 'interrupted'] as const) {
			stop.mockRejectedValueOnce(problem('the conversation has ended'));
			expect(await actOnRow(STOP, row('a', 'p', 'o', status))).toMatchObject({ kind: 'ended', text: 'Already ended.' });
			stop.mockRejectedValueOnce(problem(elsewhere));
			expect(await actOnRow(STOP, row('a', 'p', 'o', status))).toMatchObject({
				kind: 'failed',
				text: 'The session is in flight on another server; try again shortly'
			});
		}
		stop.mockRejectedValueOnce(problem(harness));
		expect(await actOnRow(STOP, row('a', 'p', 'o', 'idle'))).toMatchObject({ kind: 'failed', text: expect.stringContaining('harness') });
		stop.mockRejectedValueOnce(problem('the session is busy; try again'));
		expect((await actOnRow(STOP, row('a', 'p', 'o', 'idle'))).kind).toBe('failed');
		// No body at all: nothing says it ended, so the stop did not happen and is retryable.
		stop.mockRejectedValueOnce(new ApiError(409, 'x', undefined as never));
		expect(await actOnRow(STOP, row('a', 'p', 'o', 'running'))).toMatchObject({ kind: 'failed', text: 'Could not stop it; try again shortly.' });
		// An unrecognised detail without "try again" is still not ended.
		stop.mockRejectedValueOnce(problem('something else'));
		expect(await actOnRow(STOP, row('a', 'p', 'o', 'stopped'))).toMatchObject({ kind: 'failed', text: 'Something else' });
	});

	it('stopConflict: ended only for the exact ended detail', () => {
		const p = (detail: string) => new ApiError(409, 'x', { title: 'Conflict', status: 409, detail } as never);
		expect(stopConflict(p('the conversation has ended'))).toEqual({ ended: true });
		// IMM-2664 will rename the server's wording: both count as ended.
		expect(stopConflict(p('the session has ended'))).toEqual({ ended: true });
		expect(stopConflict(p('the conversation has ended (stopped) and cannot be resumed'))).toMatchObject({ ended: false });
		expect(stopConflict(p('busy; Try Again'))).toEqual({ ended: false, text: 'Busy; Try Again' });
		expect(stopConflict(new ApiError(409, 'x', undefined as never))).toEqual({ ended: false, text: 'Could not stop it; try again shortly.' });
	});

	it("calls the row's own project", async () => {
		stop.mockResolvedValue({});
		await actOnRow(STOP, row('a', 'proj-x'));
		expect(stop).toHaveBeenCalledWith(undefined, 'proj-x', 'a', expect.anything());
		del.mockResolvedValue(undefined);
		await actOnRow(DELETE, row('b', 'proj-y'));
		expect(del).toHaveBeenCalledWith(undefined, 'proj-y', 'b', expect.anything());
	});

	it('delete: 404 is already gone, 409 is retryable, 403 refused', async () => {
		del.mockRejectedValueOnce(err(404));
		expect((await actOnRow(DELETE, row('a'))).kind).toBe('ended');
		del.mockRejectedValueOnce(err(409));
		expect(await actOnRow(DELETE, row('b'))).toMatchObject({ kind: 'failed', text: 'detail 409' });
		del.mockRejectedValueOnce(new ApiError(409, 'x', undefined as never));
		expect(await actOnRow(DELETE, row('b'))).toMatchObject({ kind: 'failed', text: expect.stringContaining('another server') });
		del.mockRejectedValueOnce(err(403));
		expect((await actOnRow(DELETE, row('c'))).kind).toBe('refused');
	});
});

describe('delete drops the unsent draft (IMM-2596)', () => {
	it('a deleted session loses its draft; a failed delete keeps it', async () => {
		localStorage.clear();
		saveDraft(followUpKey('u1', 'a'), 'unsent');
		saveDraft(followUpKey('u1', 'b'), 'other');
		del.mockRejectedValueOnce(new ApiError(409, 'x', undefined as never));
		await actOnRow(DELETE, row('a'));
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('unsent');
		del.mockResolvedValueOnce(undefined);
		expect((await actOnRow(DELETE, row('a'))).kind).toBe('ok');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('other');
	});
});

describe('cancel turn (IMM-2452)', () => {
	const problem = (status: number, detail: string) => new ApiError(status, 'x', { title: 'T', status, detail } as never);
	const running = (id = 'a', project = 'p') => row(id, project, 'o', 'running');

	it("calls cancel-turn in the row's own project with no turn id, and 202 is cancelled", async () => {
		cancel.mockResolvedValueOnce({ turn_id: 't', cancelled_by: 'u', cancelled_at: '' });
		expect(await actOnRow(CANCEL, running('a', 'proj-x'))).toMatchObject({ kind: 'ok', text: 'Cancelled.' });
		expect(cancel).toHaveBeenCalledWith(undefined, 'proj-x', 'a', undefined, expect.objectContaining({ signal: expect.anything() }));
	});

	it('409 with no turn running is nothing to cancel; a 409 that says try again is failed; 501 cannot; 403 refused; 404 gone', async () => {
		cancel.mockRejectedValueOnce(problem(409, 'no turn of the session is running'));
		expect(await actOnRow(CANCEL, running())).toMatchObject({ kind: 'ended', text: 'Nothing to cancel.' });
		cancel.mockRejectedValueOnce(new ApiError(409, 'x', undefined as never));
		expect(await actOnRow(CANCEL, running())).toMatchObject({ kind: 'ended', text: 'Nothing to cancel.' });
		cancel.mockRejectedValueOnce(problem(409, "the session's run is on another server; try again there"));
		expect(await actOnRow(CANCEL, running())).toMatchObject({ kind: 'failed', text: expect.stringContaining('another server') });
		cancel.mockRejectedValueOnce(problem(501, 'no interrupt_turn'));
		expect(await actOnRow(CANCEL, running())).toMatchObject({ kind: 'failed', text: 'This harness cannot cancel a turn.' });
		cancel.mockRejectedValueOnce(problem(403, 'forbidden'));
		expect(await actOnRow(CANCEL, running())).toMatchObject({ kind: 'refused' });
		cancel.mockRejectedValueOnce(problem(404, 'gone'));
		expect(await actOnRow(CANCEL, running())).toMatchObject({ kind: 'ended', text: 'Already gone.' });
	});

	it('is allowed only on a running row in a project where the caller may stop', () => {
		const perms = { canStop: (p: string) => p === 'p1' };
		expect(CANCEL.allowed(perms, row('a', 'p1', 'o', 'running'))).toBe(true);
		for (const status of ['idle', 'queued', 'stopped', 'failed', 'interrupted'] as const) {
			expect(CANCEL.allowed(perms, row('a', 'p1', 'o', status))).toBe(false);
		}
		expect(CANCEL.allowed(perms, row('a', 'p2', 'o', 'running'))).toBe(false);
		expect(CANCEL.allowed({ canDelete: () => true }, row('a', 'p1', 'o', 'running'))).toBe(false);
	});

	it('the confirmation names the count and says queued messages still run; the summary says nothing to cancel', () => {
		expect(CANCEL.question(2)).toBe('Cancel the running turn of 2 sessions?');
		expect(CANCEL.confirm(1)).toBe('Cancel 1 turn');
		expect(CANCEL.warning).toMatch(/queued .* still run/i);
		expect(CANCEL.skipped?.(1)).toBe('1 session with no running turn you may cancel will be skipped.');
		const out = [
			{ id: 'a', label: 'a', kind: 'ok' as const, text: '' },
			{ id: 'b', label: 'b', kind: 'ended' as const, text: '' }
		];
		expect(summarize(CANCEL, out)).toBe('Cancelled 1, nothing to cancel 1.');
		expect(summarize(STOP, out)).toBe('Stopped 1, already ended 1.');
	});
});

describe('permissions', () => {
	it('a row is off only when no action is allowed, with a reason', () => {
		expect(rowReason({}, row('a'))).toMatch(/permission/);
		expect(rowReason({ canStop: () => true }, row('a'))).toBeNull();
		expect(rowReason({ canDelete: () => true }, row('a'))).toBeNull();
	});
	it('each action reads its own permission, per project and organization', () => {
		const perms = { canStop: (p: string, o: string) => p === 'p1' && o === 'o1', canDelete: () => false };
		expect(STOP.allowed(perms, row('a', 'p1', 'o1'))).toBe(true);
		expect(STOP.allowed(perms, row('a', 'p1', 'o2'))).toBe(false);
		expect(DELETE.allowed(perms, row('a', 'p1', 'o1'))).toBe(false);
	});
});

describe('runBulk', () => {
	it('never runs more than the bound at once, and reports each row as it ends', async () => {
		let live = 0;
		let peak = 0;
		stop.mockImplementation(async () => {
			live++;
			peak = Math.max(peak, live);
			await new Promise((r) => setTimeout(r, 5));
			live--;
			return {};
		});
		const seen: number[] = [];
		const rows = Array.from({ length: 10 }, (_, i) => row(`r${i}`));
		const out = await runBulk(STOP, rows, all, { onoutcome: (_o, done) => seen.push(done) });
		expect(peak).toBe(BULK_CONCURRENCY);
		expect(out.map((o) => o.id)).toEqual(rows.map((r) => r.id));
		expect(seen).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
	});

	it('a failure does not stop the rest; a row the caller may not act on is refused without a call', async () => {
		stop.mockImplementation(async (_c: unknown, _p: string, id: string) => {
			if (id === 'bad') throw err(500);
			return {};
		});
		const perms = { canStop: (p: string) => p !== 'locked' };
		const out = await runBulk(STOP, [row('a'), row('bad'), row('c', 'locked'), row('d')], perms);
		expect(out.map((o) => o.kind)).toEqual(['ok', 'failed', 'refused', 'ok']);
		expect(stop).toHaveBeenCalledTimes(3);
		expect(stop).not.toHaveBeenCalledWith(undefined, 'locked', 'c');
	});

	it('an empty run finishes', async () => {
		expect(await runBulk(STOP, [], all)).toEqual([]);
	});
});

describe('abort and timeout', () => {
	it('an aborted run starts no new call; the ones in flight finish', async () => {
		const ac = new AbortController();
		stop.mockImplementation(async () => {
			ac.abort();
			return {};
		});
		const out = await runBulk(STOP, Array.from({ length: 8 }, (_, i) => row(`r${i}`)), all, { signal: ac.signal, concurrency: 2 });
		// The first call aborts the run as it starts; it finishes, and no other call is started.
		expect(stop).toHaveBeenCalledTimes(1);
		expect(out).toHaveLength(1);
		expect(out.every((o) => o.kind === 'ok')).toBe(true);
	});

	it('the signal reaches the call, and aborting it mid-call reads as cancelled', async () => {
		const ac = new AbortController();
		stop.mockImplementation((_c: unknown, _p: string, _i: string, o: { signal: AbortSignal }) => new Promise((_r, rej) => o.signal.addEventListener('abort', () => rej(new DOMException('x', 'AbortError')))));
		const p = actOnRow(STOP, row('a'), ac.signal);
		ac.abort();
		expect(await p).toMatchObject({ kind: 'failed', text: 'Cancelled.' });
	});

	it('runBulk hands its signal to each call, so aborting the run cancels one in flight', async () => {
		const ac = new AbortController();
		stop.mockImplementation((_c: unknown, _p: string, _i: string, o: { signal: AbortSignal }) => new Promise((_r, rej) => o.signal.addEventListener('abort', () => rej(new DOMException('x', 'AbortError')))));
		const p = runBulk(STOP, [row('a')], all, { signal: ac.signal });
		await Promise.resolve();
		ac.abort();
		expect((await p).map((o) => o.text)).toEqual(['Cancelled.']);
	});

	it('a stop that outlasts its timeout reports still stopping and frees the worker', async () => {
		vi.useFakeTimers();
		try {
			stop.mockImplementation((_c: unknown, _p: string, id: string, o: { signal: AbortSignal }) =>
				id === 'slow' ? new Promise((_r, rej) => o.signal.addEventListener('abort', () => rej(new DOMException('x', 'AbortError')))) : Promise.resolve({})
			);
			const p = runBulk(STOP, [row('slow'), row('b'), row('c')], all, { concurrency: 1 });
			await vi.advanceTimersByTimeAsync(STOP_TIMEOUT_MS - 1);
			expect(stop).toHaveBeenCalledTimes(1);
			await vi.advanceTimersByTimeAsync(1);
			const out = await p;
			expect(out.map((o) => o.kind)).toEqual(['failed', 'ok', 'ok']);
			expect(out[0].text).toBe('Still stopping; try again shortly.');
		} finally {
			vi.useRealTimers();
		}
	});

	it('a fast stop clears its timer', async () => {
		vi.useFakeTimers();
		try {
			stop.mockResolvedValue({});
			await actOnRow(STOP, row('a'));
			expect(vi.getTimerCount()).toBe(0);
		} finally {
			vi.useRealTimers();
		}
	});
});

describe('summarize', () => {
	it('names each non-zero count', () => {
		const o = (kind: 'ok' | 'ended' | 'refused' | 'failed') => ({ id: kind, label: kind, kind, text: '' });
		expect(summarize(STOP, [o('ok'), o('ok'), o('ended'), o('refused'), o('failed')])).toBe('Stopped 2, already ended 1, refused 1, failed 1.');
		expect(summarize(DELETE, [o('ok')])).toBe('Deleted 1.');
		expect(summarize(DELETE, [])).toBe('Nothing to do.');
	});
});
